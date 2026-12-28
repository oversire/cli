package work_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

// linked is the fake tracker behind a connection that a test can cut.
type linked struct {
	*adaptertest.FakeTracker
	mu      sync.Mutex
	silent  bool                    // no answer, after the time limit of an adapter
	lost    bool                    // a comment arrives, but its answer does not
	refuse  func(what string) error // nil: it takes each write
	written []string                // the writes that arrived, in their order
}

func (l *linked) set(change func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	change()
}

func (l *linked) reach(ctx context.Context) error {
	l.mu.Lock()
	silent := l.silent
	l.mu.Unlock()
	if !silent {
		return nil
	}
	select {
	case <-ctx.Done():
		return vendors.Transport(ctx.Err())
	case <-time.After(30 * time.Second):
		return vendors.Transport(errors.New("Get https://tracker.fake: timeout"))
	}
}

func (l *linked) write(ctx context.Context, what string, do func() error) error {
	if err := l.reach(ctx); err != nil {
		return err
	}
	l.mu.Lock()
	refuse := l.refuse
	l.mu.Unlock()
	if refuse != nil {
		if err := refuse(what); err != nil {
			return err
		}
	}
	if err := do(); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.written = append(l.written, what)
	return nil
}

func (l *linked) Update(ctx context.Context, ref vendors.ItemRef, p source.ItemPatch) error {
	raw, _ := json.Marshal(p)
	return l.write(ctx, ref.ID+" "+string(raw), func() error { return l.FakeTracker.Update(ctx, ref, p) })
}

func (l *linked) Comment(ctx context.Context, ref vendors.ItemRef, text string) error {
	err := l.write(ctx, ref.ID+" "+text, func() error { return l.FakeTracker.Comment(ctx, ref, text) })
	l.mu.Lock()
	defer l.mu.Unlock()
	if err == nil && l.lost {
		return vendors.Transport(errors.New("the connection closed"))
	}
	return err
}

func (l *linked) Comments(ctx context.Context, ref vendors.ItemRef) ([]source.Comment, error) {
	if err := l.reach(ctx); err != nil {
		return nil, err
	}
	return l.FakeTracker.Comments(ctx, ref)
}

func (l *linked) Members(ctx context.Context) ([]vendors.PersonDetail, error) {
	if err := l.reach(ctx); err != nil {
		return nil, err
	}
	return l.FakeTracker.Members(ctx)
}

func (l *linked) Labels(ctx context.Context, p vendors.ProjectRef) ([]source.StatusOption, error) {
	if err := l.reach(ctx); err != nil {
		return nil, err
	}
	return l.FakeTracker.Labels(ctx, p)
}

type oneVendor struct{ p vendors.Adapter }

func (v oneVendor) Provider(context.Context, vendors.AccountID) (vendors.Adapter, error) {
	return v.p, nil
}
func (oneVendor) Name(string) string          { return "Fake" }
func (oneVendor) Emitted(string, string) bool { return false }

// written keeps the event rows.
type written struct {
	mu   sync.Mutex
	list []event.Draft
}

func (*written) Human() string { return "me@example.com" }

func (w *written) Add(_ context.Context, d event.Draft) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.list = append(w.list, d)
}

func (w *written) last() event.Draft {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.list[len(w.list)-1]
}

func (w *written) kinds() (out []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, d := range w.list {
		out = append(out, d.Kind+" "+d.Item)
	}
	return out
}

// docs is the one loaded project of the board. Each read gives its own copy, as the docs of the poll do.
type docs struct {
	mu   sync.Mutex
	ref  session.ProjectRef
	body []byte
}

func (p *docs) put(s source.ProjectSnapshot) error {
	raw, err := json.Marshal(s)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ref, p.body = s.Summary.Ref, raw
	return err
}

func (p *docs) Snapshot(key string) (s source.ProjectSnapshot, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return s, key == p.ref.StoreKey() && json.Unmarshal(p.body, &s) == nil
}

func (p *docs) ProjectRefs() ([]session.ProjectRef, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return []session.ProjectRef{p.ref}, nil
}

func (*docs) Activity(string, time.Time) ([]source.ActivityEntry, error) { return nil, nil }

// daemon is one start of the board and its sender on the files of a rig.
type daemon struct {
	t       *testing.T
	db      *corestore.DB
	docs    docs
	store   *fleet.Records
	set     *settings.Book
	tracker *linked
	rows    *written
	away    atomic.Bool // this machine is not the home

	outbox *work.Outbox
	board  *work.Board
	book   *webserver.ActionBook
	stop   func()

	mu    sync.Mutex
	reads int // the reads of a project that the board asked for
}

// newDaemon loads FAKE-2 with the open sub-items FAKE-3 and on, and starts the board. Call it in a synctest bubble.
func newDaemon(t *testing.T, subItems int) *daemon {
	t.Helper()
	dir := t.TempDir()
	db := fleettest.DB(t, dir)
	set, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: &written{}})
	must(t, err)
	d := &daemon{t: t, db: db, set: set, rows: &written{}, tracker: &linked{FakeTracker: adaptertest.NewFakeTracker()},
		store: fleet.NewRecords(db, webserver.RecordShapes(), time.Now)}
	for range subItems {
		_, err := d.tracker.Create(t.Context(), vendors.ProjectRef{}, source.ItemDraft{Title: "Sub", Parent: "i2"})
		must(t, err)
	}
	d.start()
	d.load()
	t.Cleanup(func() { d.stop() })
	return d
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// start opens the list of the file, and runs the sender until stop.
func (d *daemon) start() {
	d.t.Helper()
	outbox, err := work.OpenOutbox(d.t.Context(), d.db)
	must(d.t, err)
	d.outbox = outbox
	d.board = work.NewBoard(work.Options{Docs: &d.docs, Vendors: oneVendor{d.tracker}, Settings: d.set, Store: d.store, Rows: d.rows,
		Machine: func() string { return "mbp" }, Home: func() bool { return !d.away.Load() }, Outbox: outbox,
		Refresh: func(_ context.Context, r vendors.VendorRefresh) (vendors.VendorRefreshAnswer, error) {
			d.mu.Lock()
			defer d.mu.Unlock()
			if !r.Hint {
				d.reads++
			}
			return vendors.VendorRefreshAnswer{}, nil
		}})
	d.book = webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Human: "me@example.com"})
	rel := work.NewRelations(d.board, filepath.Join(d.t.TempDir(), "relations.json"))
	d.book.Add(work.NewItemWrites(d.board, rel).Actions()...)
	d.book.Add(work.NewReads(d.board, rel).Actions()...)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := d.board.SendUnsent(ctx); err != nil {
			d.t.Error(err)
		}
	}()
	d.stop = func() { cancel(); <-done }
}

func (d *daemon) readCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reads
}

// load reads the project of the tracker into the docs, as the poll does.
func (d *daemon) load() {
	d.t.Helper()
	ctx, f := d.t.Context(), d.tracker.FakeTracker
	projects, err := f.Projects(ctx)
	must(d.t, err)
	read := source.TrackerRead{Summary: projects[0]}
	ref := projects[0].Ref
	read.StatusOptions, err = f.Statuses(ctx, ref)
	must(d.t, err)
	read.Items, err = f.Items(ctx, ref, time.Time{}, 100)
	must(d.t, err)
	read.Index, err = f.Index(ctx, ref)
	must(d.t, err)
	time.Sleep(time.Second) // a read that starts after the last write
	read.FetchedAt = time.Now()
	for n := range read.Items {
		if read.Items[n].Fields == nil {
			read.Items[n].Fields = map[string]string{}
		}
	}
	must(d.t, d.docs.put(source.ProjectSnapshot{TrackerRead: read, Me: "Me", MeID: "me", Fields: []source.Field{
		{ID: "state", Name: "Status", Options: read.StatusOptions},
		{ID: "priority", Name: "Priority", Options: source.Priorities},
	}}))
	d.board.Changed()
}

func (d *daemon) run(id string, args map[string]any) app.AppCallResult {
	d.t.Helper()
	raw, err := json.Marshal(args)
	must(d.t, err)
	who := event.Actor{Type: event.ActorHuman, Via: "cli", Machine: "mbp"}
	res, err := d.book.Command(d.t.Context(), who, id, app.ActionRequest{Args: raw})
	must(d.t, err)
	return res
}

// does runs an action that must give the summary.
func (d *daemon) does(id string, args map[string]any, summary string) {
	d.t.Helper()
	if res := d.run(id, args); res.Summary != summary {
		d.t.Errorf("%s %v: %s %q, want %q", id, args, res.Status, res.Summary, summary)
	}
}

func (d *daemon) view(key string) (v work.ItemView) {
	d.t.Helper()
	res := d.run("item.get", map[string]any{"key": key, "full": true})
	must(d.t, json.Unmarshal(res.Data, &v))
	return v
}

func (d *daemon) listed(key string) work.ItemRow {
	d.t.Helper()
	var list work.ItemList
	must(d.t, json.Unmarshal(d.run("item.list", map[string]any{}).Data, &list))
	n := slices.IndexFunc(list.Items, func(r work.ItemRow) bool { return r.Key == key })
	if n < 0 {
		d.t.Fatalf("item.list has no %s", key)
	}
	return list.Items[n]
}

func (d *daemon) markdown(key string) string {
	d.t.Helper()
	var data struct{ Markdown string }
	must(d.t, json.Unmarshal(d.run("item.markdown", map[string]any{"key": key}).Data, &data))
	return data.Markdown
}

// kept gives the count of the documents of the list.
func (d *daemon) kept() int {
	d.t.Helper()
	all, err := d.db.Docs("tracker.unsent").All(d.t.Context())
	must(d.t, err)
	return len(all)
}

func (d *daemon) writes() []string {
	d.tracker.mu.Lock()
	defer d.tracker.mu.Unlock()
	return slices.Clone(d.tracker.written)
}

func (d *daemon) silence(on bool) { d.tracker.set(func() { d.tracker.silent = on }) }

// later lets the sender try again.
func later() {
	time.Sleep(11 * time.Minute)
	synctest.Wait()
}

type args = map[string]any

const (
	noAnswer = "Saved. Fake does not have it yet: no answer. OverSire tries again in 30 s."
	doing    = `i2 {"status":"doing"}`
)

func TestUnsentTrackerAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDaemon(t, 0)
		d.does("item.setStatus", args{"key": "FAKE-2", "status": "progress"}, "FAKE-2 is In Progress.")
		d.does("item.comment", args{"key": "FAKE-2", "body": "Done."}, "Comment added to FAKE-2.")
		d.does("item.assignMe", args{"key": "FAKE-2"}, "FAKE-2 is assigned to you.")
		if got, want := d.writes(), []string{doing, "i2 Done."}; !slices.Equal(got, want) {
			t.Errorf("writes %q", got)
		}
		if got, want := d.rows.kinds(), []string{"item.state_changed FAKE-2"}; !slices.Equal(got, want) {
			t.Errorf("rows %q", got)
		}
		if v := d.view("FAKE-2"); d.kept() != 0 || v.Unsent != nil || d.readCount() != 3 {
			t.Errorf("%d documents, %+v, %d reads", d.kept(), v.Unsent, d.readCount())
		}
	})
}

// A change with no answer shows in each read, and goes to the tracker one time, in its order.
func TestUnsentNoAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDaemon(t, 1)
		_, err := d.tracker.CreateLabel(t.Context(), vendors.ProjectRef{}, "web", "")
		must(t, err)
		api, err := d.tracker.CreateLabel(t.Context(), vendors.ProjectRef{}, "api", "")
		must(t, err)
		// The tracker gives its lists one time: they are kept.
		d.does("item.setLabels", args{"key": "FAKE-2", "labels": []string{"web"}}, "FAKE-2 labels: web.")
		d.does("item.assign", args{"key": "FAKE-2", "people": []string{}}, "FAKE-2 has no assignee.")
		d.tracker.set(func() { d.tracker.written = nil })
		d.load()
		reads, rows := d.readCount(), len(d.rows.kinds())

		d.silence(true)
		start := time.Now()
		d.does("item.setStatus", args{"key": "FAKE-2", "status": "progress"}, noAnswer)
		if waited := time.Since(start); waited != 2*time.Second {
			t.Errorf("the command waited %s", waited)
		}
		d.does("item.setPriority", args{"key": "FAKE-2", "priority": "high"}, noAnswer)
		d.does("item.setLabels", args{"key": "FAKE-2", "labels": []string{"api"}}, noAnswer)
		d.does("item.setLabels", args{"key": "FAKE-2", "add": []string{"web"}}, noAnswer)
		d.does("item.assign", args{"key": "FAKE-2", "people": []string{"me"}}, noAnswer)
		d.does("item.comment", args{"key": "FAKE-2", "body": "The total is ready."}, noAnswer)
		d.does("item.setStatus", args{"key": "FAKE-3", "status": "progress"}, noAnswer)

		start = time.Now()
		v, row := d.view("FAKE-2"), d.listed("FAKE-2")
		if waited := time.Since(start); waited != 2*time.Second {
			t.Errorf("the read waited %s", waited)
		}
		time.Sleep(30 * time.Second) // the try ends
		v, row = d.view("FAKE-2"), d.listed("FAKE-2")
		for name, got := range map[string]work.ItemRow{"item.get": v.ItemRow, "item.list": row} {
			u := got.Unsent
			if got.Status != "In Progress" || got.Priority != "High" || !slices.Equal(got.Labels, []string{"api", "web"}) ||
				!slices.Equal(got.Assignees, []string{"Me"}) || u == nil || u.Tracker != "Fake" || u.Count != 5 || u.Comments != 1 ||
				!slices.Equal(u.Fields, []string{"status", "priority", "assignees", "labels"}) || u.Since == "" ||
				u.Reason != "No answer from the vendor" {
				t.Errorf("%s: %+v %+v", name, got, u)
			}
		}
		if n := len(v.Comments); v.CommentCount != 1 || n != 1 || !v.Comments[0].Unsent || v.Comments[0].Author != "Me" {
			t.Errorf("comments %d %+v", v.CommentCount, v.Comments)
		}
		if len(v.SubItems) != 1 || v.SubItems[0].Unsent != "Fake" {
			t.Errorf("sub-items %+v", v.SubItems)
		}
		md := d.markdown("FAKE-2")
		for _, want := range []string{"Status: In Progress", "The total is ready.",
			"Not in Fake yet: Status, Priority, Assignees, Labels, 1 comment. Since "} {
			if !strings.Contains(md, want) {
				t.Errorf("markdown has no %q:\n%s", want, md)
			}
		}
		if d.readCount() != reads || len(d.writes()) != 0 {
			t.Errorf("%d reads, writes %q", d.readCount()-reads, d.writes())
		}
		// The command writes its row also when the change waits.
		if got := d.rows.kinds()[rows:]; !slices.Equal(got, []string{"item.state_changed FAKE-2", "item.state_changed FAKE-3"}) {
			t.Errorf("rows %q", got)
		}

		d.silence(false)
		later()
		want := []string{doing, `i2 {"priority":"high"}`, `i2 {"labels":["` + api + `"]}`}
		got := slices.DeleteFunc(d.writes(), func(w string) bool { return strings.HasPrefix(w, "i3 ") })
		if len(got) != 6 || !slices.Equal(got[:3], want) || got[4] != `i2 {"assignees":["me"]}` || got[5] != "i2 The total is ready." {
			t.Errorf("writes %q", got)
		}
		if len(d.writes()) != 7 || d.kept() != 0 || d.listed("FAKE-2").Unsent != nil || d.listed("FAKE-2").Status != "In Progress" {
			t.Errorf("%d documents, writes %q", d.kept(), d.writes())
		}
	})
}

func TestUnsentChangeAtTheTracker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDaemon(t, 0)
		d.silence(true)
		d.does("item.setStatus", args{"key": "FAKE-2", "status": "progress"}, noAnswer)
		ref, title, done := vendors.ItemRef{ID: "i2"}, "Another title", "done"
		must(t, d.tracker.FakeTracker.Update(t.Context(), ref, source.ItemPatch{Title: &title, Status: &done}))
		d.load()
		if row := d.listed("FAKE-2"); row.Title != title || row.Status != "In Progress" {
			t.Errorf("while it waits: %q %q", row.Title, row.Status)
		}
		d.silence(false)
		later()
		if row := d.listed("FAKE-2"); row.Status != "In Progress" { // no read has it yet
			t.Errorf("after the send: %q", row.Status)
		}
		todo := "todo"
		must(t, d.tracker.FakeTracker.Update(t.Context(), ref, source.ItemPatch{Status: &todo}))
		d.load()
		if row := d.listed("FAKE-2"); row.Status != "Todo" || row.Unsent != nil {
			t.Errorf("after the send, the tracker wins: %q %+v", row.Status, row.Unsent)
		}
	})
}

// A new start sends the changes of the file, and a comment that the tracker has does not go again.
func TestUnsentAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDaemon(t, 0)
		d.tracker.set(func() { d.tracker.lost = true })
		d.does("item.comment", args{"key": "FAKE-2", "body": "The **total** is ready."}, noAnswer)
		d.silence(true)
		d.does("item.setStatus", args{"key": "FAKE-2", "status": "progress"}, noAnswer)
		d.stop()
		d.tracker.set(func() { d.tracker.silent, d.tracker.lost = false, false })
		d.start()
		later()
		if got, want := d.writes(), []string{"i2 The **total** is ready.", doing}; !slices.Equal(got, want) || d.kept() != 0 {
			t.Errorf("writes %q, %d documents", got, d.kept())
		}
	})
}

func TestUnsentRefused(t *testing.T) {
	const reason = "A time entry is open. Stop it first."
	no := func(part string) func(string) error {
		return func(what string) error {
			if strings.Contains(what, part) {
				return vendors.Vendor("409", reason)
			}
			return nil
		}
	}
	synctest.Test(t, func(t *testing.T) {
		d := newDaemon(t, 0)
		// In time: the error, the value of the tracker and no row.
		d.tracker.set(func() { d.tracker.refuse = no("status") })
		d.does("item.setStatus", args{"key": "FAKE-2", "status": "progress"}, reason)
		if row := d.listed("FAKE-2"); row.Status != "Todo" || row.Unsent != nil || d.kept() != 0 || len(d.rows.kinds()) != 0 {
			t.Errorf("in time: %q %+v, rows %q", row.Status, row.Unsent, d.rows.kinds())
		}

		// Late: the change stays as refused, and the next one goes.
		d.silence(true)
		d.does("item.setStatus", args{"key": "FAKE-2", "status": "progress"}, noAnswer)
		d.does("item.setPriority", args{"key": "FAKE-2", "priority": "high"}, noAnswer)
		d.silence(false)
		reads := d.readCount()
		later()
		u := d.listed("FAKE-2").Unsent
		if u == nil || u.Count != 0 || len(u.Refused) != 1 || d.listed("FAKE-2").Status != "Todo" {
			t.Fatalf("late: %+v", u)
		}
		refused := u.Refused[0]
		if refused.Text != "state to In Progress" || refused.Now != "The state is Todo again." || refused.Reason != reason {
			t.Errorf("late: %+v", refused)
		}
		if got := d.writes(); !slices.Equal(got, []string{`i2 {"priority":"high"}`}) || d.readCount() == reads {
			t.Errorf("late: writes %q", got)
		}
		row := d.rows.last()
		if row.Kind != "item.change_refused" || row.ActorType != event.ActorProvider || row.Actor != "Fake" ||
			row.ID != "app:mbp:FAKE-2:refused:"+refused.ID || row.Summary != "Refused: state to In Progress. "+reason {
			t.Errorf("row %+v", row)
		}
		want := `Fake refused a change: state to In Progress. "` + reason + `" Change id: ` + refused.ID + "."
		if md := d.markdown("FAKE-2"); !strings.Contains(md, want) || strings.Contains(md, "Not in Fake yet") {
			t.Errorf("markdown:\n%s", md)
		}

		d.does("item.sendChanges", args{"key": "FAKE-2"}, "FAKE-2 has no change to send.")
		d.does("item.sendChanges", args{"key": "fake-2", "change": refused.ID}, reason) // it stays as refused
		d.tracker.set(func() { d.tracker.refuse = nil })
		d.does("item.sendChanges", args{"key": "FAKE-2", "change": refused.ID}, "1 change of FAKE-2 is at Fake now.")
		if row := d.listed("FAKE-2"); row.Status != "In Progress" || row.Unsent != nil || d.kept() != 0 {
			t.Errorf("sent again: %q %+v", row.Status, row.Unsent)
		}

		d.silence(true)
		d.tracker.set(func() { d.tracker.refuse = no("status") })
		d.does("item.setStatus", args{"key": "FAKE-2", "status": "done"}, noAnswer)
		d.silence(false)
		later()
		id := d.listed("FAKE-2").Unsent.Refused[0].ID
		d.does("item.dropChange", args{"key": "FAKE-2", "change": id}, "Deleted the change of FAKE-2.")
		if d.listed("FAKE-2").Unsent != nil || d.kept() != 0 {
			t.Errorf("after drop: %d documents", d.kept())
		}
	})
}

// item send and item drop-change act on the changes that wait.
func TestUnsentSendAndDrop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDaemon(t, 0)
		d.silence(true)
		d.does("item.comment", args{"key": "FAKE-2", "body": "One."}, noAnswer)
		id := d.view("FAKE-2").Comments[0].ID
		time.Sleep(30 * time.Second) // the try ends
		d.does("item.dropChange", args{"key": "FAKE-2", "change": "1"}, "FAKE-2 has no change 1.")
		d.does("item.dropChange", args{"key": "FAKE-2", "change": id}, "Deleted the change of FAKE-2.")
		later()
		d.does("item.setStatus", args{"key": "FAKE-2", "status": "progress"}, noAnswer)
		time.Sleep(40 * time.Second) // the first try ended, and the change waits
		d.silence(false)
		if md := d.markdown("FAKE-2"); !strings.Contains(md, "Not in Fake yet: Status. Since ") || !strings.Contains(md, "Next try in ") ||
			!strings.Contains(md, "Change ids: ") {
			t.Errorf("markdown:\n%s", md)
		}
		d.does("item.sendChanges", args{"key": "FAKE-2"}, "1 change of FAKE-2 is at Fake now.")
		if got := d.writes(); !slices.Equal(got, []string{doing}) || d.kept() != 0 {
			t.Errorf("writes %q, %d documents", got, d.kept())
		}
	})
}

// The wait is for one command, not for each of its writes.
func TestUnsentManySubItems(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDaemon(t, 30)
		d.silence(true)
		start := time.Now()
		d.does("item.setStatus", args{"key": "FAKE-2", "status": "done", "subItems": true}, noAnswer)
		if waited := time.Since(start); waited != 2*time.Second || d.kept() != 31 {
			t.Errorf("waited %s, %d documents", waited, d.kept())
		}
		d.silence(false)
		later()
		if len(d.writes()) != 31 || d.kept() != 0 {
			t.Errorf("%d writes, %d documents", len(d.writes()), d.kept())
		}
	})
}

func TestUnsentNotTheHome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDaemon(t, 0)
		d.silence(true)
		d.does("item.setStatus", args{"key": "FAKE-2", "status": "progress"}, noAnswer)
		d.stop()
		d.away.Store(true)
		d.silence(false)
		d.start()
		later()
		if len(d.writes()) != 0 || d.kept() != 1 || d.outbox.Waiting() == "" {
			t.Errorf("writes %q, %d documents", d.writes(), d.kept())
		}
		// A write of a machine that is not the home goes to the tracker, as before.
		d.does("item.setPriority", args{"key": "FAKE-2", "priority": "low"}, "FAKE-2 has priority Low.")
		d.away.Store(false)
		later()
		if len(d.writes()) != 2 || d.kept() != 0 || d.outbox.Waiting() != "" {
			t.Errorf("home again: writes %q, %d documents", d.writes(), d.kept())
		}
	})
}

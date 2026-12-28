package work_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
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
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/internal/tracker/builtin"
	"github.com/oversire/cli/internal/tracker/builtin/builtintest"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

// linked is the fake tracker behind a connection that a test can cut.
type linked struct {
	*adaptertest.FakeTracker
	mu      sync.Mutex
	silent  bool                        // no answer, after the time limit of an adapter
	lost    bool                        // a write arrives, but its answer does not
	refuse  func(what string) error     // nil: it takes each write
	written []string                    // the writes that arrived, in their order
	notes   map[string][]source.Comment // of intake items and epics: the fake keeps none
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
	if l.lost {
		return vendors.Transport(errors.New("the connection closed"))
	}
	return nil
}

// read does a read that a silent tracker does not answer.
func read[T any](ctx context.Context, l *linked, do func() (T, error)) (out T, err error) {
	if err := l.reach(ctx); err != nil {
		return out, err
	}
	return do()
}

func (l *linked) note(id, text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.notes[id] = append(l.notes[id], source.Comment{Body: text, CreatedAt: time.Now()})
}

func (l *linked) Update(ctx context.Context, ref vendors.ItemRef, p source.ItemPatch) error {
	raw, _ := json.Marshal(p)
	return l.write(ctx, ref.ID+" "+string(raw), func() error { return l.FakeTracker.Update(ctx, ref, p) })
}

func (l *linked) Comment(ctx context.Context, ref vendors.ItemRef, text string) error {
	return l.write(ctx, ref.ID+" "+text, func() error {
		if _, err := l.Item(ctx, ref); err == nil {
			return l.FakeTracker.Comment(ctx, ref, text)
		}
		l.note(ref.ID, text)
		return nil
	})
}

func (l *linked) Comments(ctx context.Context, ref vendors.ItemRef) ([]source.Comment, error) {
	return read(ctx, l, func() ([]source.Comment, error) {
		list, err := l.FakeTracker.Comments(ctx, ref)
		l.mu.Lock()
		defer l.mu.Unlock()
		return append(list, l.notes[ref.ID]...), err
	})
}

func (l *linked) Relations(ctx context.Context, ref vendors.ItemRef) ([]source.ItemRelation, error) {
	return read(ctx, l, func() ([]source.ItemRelation, error) { return l.FakeTracker.Relations(ctx, ref) })
}

func (l *linked) Relate(ctx context.Context, ref vendors.ItemRef, p source.RelationPatch) error {
	return l.write(ctx, ref.ID+" relate", func() error { return l.FakeTracker.Relate(ctx, ref, p) })
}

func (l *linked) Links(ctx context.Context, ref vendors.ItemRef) ([]string, error) {
	return read(ctx, l, func() ([]string, error) { return l.FakeTracker.Links(ctx, ref) })
}

func (l *linked) AddLink(ctx context.Context, ref vendors.ItemRef, url, title string) error {
	return l.write(ctx, ref.ID+" link "+url, func() error { return l.FakeTracker.AddLink(ctx, ref, url, title) })
}

func (l *linked) Attachments(ctx context.Context, ref vendors.ItemRef) ([]source.Attachment, error) {
	return read(ctx, l, func() ([]source.Attachment, error) { return l.FakeTracker.Attachments(ctx, ref) })
}

func (l *linked) Attach(ctx context.Context, ref vendors.ItemRef, f source.Upload) (id string, err error) {
	err = l.write(ctx, ref.ID+" attach "+f.Name, func() (err error) {
		id, err = l.FakeTracker.Attach(ctx, ref, f)
		return err
	})
	return id, err
}

func (l *linked) SetEpic(ctx context.Context, ref vendors.ItemRef, epicID string) error {
	return l.write(ctx, ref.ID+" epic "+epicID, func() error { return l.FakeTracker.SetEpic(ctx, ref, epicID) })
}

func (l *linked) UpdateEpic(ctx context.Context, e source.Epic, p source.EpicPatch) (out source.Epic, err error) {
	err = l.write(ctx, e.ID+" edit", func() (err error) {
		out, err = l.FakeTracker.UpdateEpic(ctx, e, p)
		return err
	})
	return out, err
}

func (l *linked) PostEpicUpdate(ctx context.Context, e source.Epic, h source.EpicHealth, note string) error {
	return l.write(ctx, e.ID+" post "+note, func() error {
		l.note(e.ID, note)
		return l.FakeTracker.PostEpicUpdate(ctx, e, h, note)
	})
}

func (l *linked) Intake(ctx context.Context, p vendors.ProjectRef, statuses ...source.IntakeStatus) ([]source.IntakeItem, error) {
	return read(ctx, l, func() ([]source.IntakeItem, error) { return l.FakeTracker.Intake(ctx, p, statuses...) })
}

func (l *linked) Triage(ctx context.Context, p vendors.ProjectRef, i source.IntakeItem, a source.IntakeAction) error {
	return l.write(ctx, i.ID+" "+string(a.Kind), func() error {
		if a.Kind == "update" { // the fake has no edit of an intake item
			return nil
		}
		return l.FakeTracker.Triage(ctx, p, i, a)
	})
}

func (l *linked) Members(ctx context.Context) ([]vendors.PersonDetail, error) {
	return read(ctx, l, func() ([]vendors.PersonDetail, error) { return l.FakeTracker.Members(ctx) })
}

func (l *linked) Labels(ctx context.Context, p vendors.ProjectRef) ([]source.StatusOption, error) {
	return read(ctx, l, func() ([]source.StatusOption, error) { return l.FakeTracker.Labels(ctx, p) })
}

// oneVendor gives the fake for each account but the built-in one, which holds the bytes of the files.
type oneVendor struct{ p, own vendors.Adapter }

func (v oneVendor) Provider(_ context.Context, a vendors.AccountID) (vendors.Adapter, error) {
	if a.Provider == vendors.BuiltinID {
		return v.own, nil
	}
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

	tickets *tracker.Store
	own     vendors.Adapter // of the ticket store
	clock   atomic.Int64    // of the ticket store, in Unix seconds: zero is now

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
	d := &daemon{t: t, db: db, set: set, rows: &written{}, store: fleet.NewRecords(db, webserver.RecordShapes(), time.Now),
		tracker: &linked{FakeTracker: adaptertest.NewFakeTracker(), notes: map[string][]source.Comment{}}}
	d.tracker.Caps = append(d.tracker.Caps, source.CapEpics, source.CapEpicHealth)
	log, err := event.New(t.Context(), db)
	must(t, err)
	d.tickets = tracker.New(db, log, t.TempDir(), func() time.Time {
		if at := d.clock.Load(); at != 0 {
			return time.Unix(at, 0)
		}
		return time.Now()
	})
	must(t, db.Migrate(t.Context(), "tracker", d.tickets.Module().Schema))
	registry := vendors.NewRegistry(builtin.Descriptor(d.tickets, func() string { return "https://mac.test" }))
	d.own, err = registry.Make(vendors.Account{ID: builtintest.Account})
	must(t, err)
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
	d.outbox, d.tickets.Held = outbox, outbox.Hashes
	d.board = work.NewBoard(work.Options{Docs: &d.docs, Vendors: oneVendor{d.tracker, d.own}, Settings: d.set, Store: d.store, Rows: d.rows,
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
	rel := work.NewRelations(d.board, d.db)
	d.book.Add(work.NewItemWrites(d.board, rel).Actions()...)
	d.book.Add(work.NewReads(d.board, rel).Actions()...)
	d.book.Add(work.NewEpicReads(d.board, rel, func() work.Signals { return work.Signals{} }).Actions()...)
	d.book.Add(work.NewEpicWrites(d.board).Actions()...)
	d.book.Add(work.NewIntakeWrites(d.board, noBranches{}).Actions()...)
	d.book.Add(work.NewItemParts(d.board, func(string) []work.SessionFact { return nil }).Actions()...)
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
	got := source.TrackerRead{Summary: projects[0]}
	ref := projects[0].Ref
	got.StatusOptions, err = f.Statuses(ctx, ref)
	must(d.t, err)
	got.Items, err = f.Items(ctx, ref, time.Time{}, 100)
	must(d.t, err)
	got.Index, err = f.Index(ctx, ref)
	must(d.t, err)
	got.Epics, err = f.Epics(ctx, ref)
	must(d.t, err)
	got.Intake, err = f.Intake(ctx, ref)
	must(d.t, err)
	time.Sleep(time.Second) // a read that starts after the last write
	got.FetchedAt = time.Now()
	for n := range got.Items {
		if got.Items[n].Fields == nil {
			got.Items[n].Fields = map[string]string{}
		}
	}
	must(d.t, d.docs.put(source.ProjectSnapshot{TrackerRead: got, Me: "Me", MeID: "me", Fields: []source.Field{
		{ID: "state", Name: "Status", Options: got.StatusOptions},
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

type noBranches struct{}

func (noBranches) Bind(context.Context, event.Actor, work.Subject, work.Request, string) (work.WorktreeBinding, error) {
	return work.WorktreeBinding{}, nil
}

func (noBranches) Ensure(context.Context, event.Actor, work.Subject, string) (work.WorktreeBinding, error) {
	return work.WorktreeBinding{}, nil
}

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
		d.view("FAKE-2")
		if waited := time.Since(start); waited != 2*time.Second {
			t.Errorf("the read waited %s", waited)
		}
		time.Sleep(30 * time.Second) // the try ends
		v, row := d.view("FAKE-2"), d.listed("FAKE-2")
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

func TestUnsentManyItemsToAnEpic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDaemon(t, 20)
		s := d.seed()
		var keys []string
		for _, i := range d.view("FAKE-2").SubItems {
			keys = append(keys, i.Key)
		}
		d.silence(true)
		start := time.Now()
		d.does("epic.addItems", args{"epic": s.epic, "keys": keys}, noAnswer)
		if waited := time.Since(start); waited != 2*time.Second || d.kept() != 20 || d.epic(s.epic).Progress.Total != 21 {
			t.Errorf("waited %s, %d documents", waited, d.kept())
		}
		d.silence(false)
		later()
		if len(d.writes()) != 20 || d.kept() != 0 {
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

// seeded are the ids of the epic "Checkout", which has FAKE-1, and of an intake item.
type seeded struct{ epic, intake, work string }

// seed adds an epic and an intake item, and reads the project again.
func (d *daemon) seed() seeded {
	d.t.Helper()
	ctx, f := d.t.Context(), d.tracker.FakeTracker
	projects, err := f.Projects(ctx)
	must(d.t, err)
	e, err := f.CreateEpic(ctx, projects[0].Ref, source.EpicDraft{Title: "Checkout"})
	must(d.t, err)
	must(d.t, f.SetEpic(ctx, vendors.ItemRef{ID: "i1"}, e.ID))
	_, in, err := f.CreateIntake(ctx, projects[0].Ref, source.ItemDraft{Title: "Faster payment"})
	must(d.t, err)
	d.load()
	return seeded{e.ID, in.ID, in.WorkItemID}
}

func (d *daemon) epic(id string) (v work.EpicView) {
	d.t.Helper()
	must(d.t, json.Unmarshal(d.run("epic.show", args{"epic": id}).Data, &v))
	return v
}

func (d *daemon) intake() []work.IntakeRow {
	d.t.Helper()
	var list work.IntakeList
	must(d.t, json.Unmarshal(d.run("intake.list", args{"project": "FAKE"}).Data, &list))
	return list.Items
}

// marked tells that the mark names only the field.
func marked(u *work.Unsent, field string) bool {
	return u != nil && slices.Equal(u.Fields, []string{field})
}

func (d *daemon) related(key string, kind source.RelationKind, other string) bool {
	d.t.Helper()
	return slices.ContainsFunc(d.view(key).Relations, func(r work.ItemRelated) bool { return r.Kind == kind && r.Key == other })
}

// Each kind of write of a linked item, epic or intake item shows at once, and goes to the tracker one time, also when
// the answer of the tracker was lost.
func TestUnsentKinds(t *testing.T) {
	const link = "https://example.com/pay"
	other := source.ItemRelation{Kind: source.RelRelatesTo, Item: vendors.ItemRef{ID: "i1", Key: "FAKE-1",
		Project: vendors.ProjectRef{Account: adaptertest.NewFakeTracker().Account(), ID: "p1", Key: "FAKE"}}}
	inEpic := func(d *daemon, s seeded) bool {
		v := d.view("FAKE-2")
		return v.Epic != "" && d.epic(s.epic).Progress.Total == 2
	}
	gone := func(d *daemon, _ seeded) bool { return len(d.intake()) == 0 }
	intake := func(more args) func(seeded) args {
		return func(s seeded) args {
			a := args{"project": "FAKE", "id": s.intake}
			maps.Copy(a, more)
			return a
		}
	}
	for _, row := range []struct {
		name, action string
		args         func(seeded) args
		shows        func(*daemon, seeded) bool // the read has the change
		on, field    string                     // the item or the epic with the mark of the change; "": no mark
		writes       []string                   // {epic}, {intake} and {work} are the ids of the seed
		again        bool                       // the same write again is harmless, so no check comes before it
	}{
		{"relate", "item.relate", func(seeded) args { return args{"key": "FAKE-2", "kind": "blockedBy", "other": "FAKE-1"} },
			func(d *daemon, _ seeded) bool {
				return d.related("FAKE-2", source.RelBlockedBy, "FAKE-1") && d.related("FAKE-1", source.RelBlocks, "FAKE-2")
			}, "FAKE-2", "relations", []string{"i2 relate"}, false},
		{"relations of an update", "item.update", func(seeded) args { return args{"key": "FAKE-2", "relations": []source.ItemRelation{other}} },
			func(d *daemon, _ seeded) bool { return d.related("FAKE-2", source.RelRelatesTo, "FAKE-1") },
			"FAKE-2", "relations", []string{"i2 relate"}, false},
		{"link", "item.link", func(seeded) args { return args{"key": "FAKE-2", "url": link} },
			func(d *daemon, _ seeded) bool {
				var list []string
				must(d.t, json.Unmarshal(d.run("item.links", args{"key": "FAKE-2"}).Data, &list))
				v := d.view("FAKE-2")
				return slices.Equal(list, []string{link}) && slices.Equal(v.Links, list) &&
					strings.Contains(d.markdown("FAKE-2"), "## Links\n- "+link)
			}, "FAKE-2", "links", []string{"i2 link " + link}, false},
		{"file", "item.attach", func(seeded) args { return args{"key": "FAKE-2", "name": "plan.pdf", "data": "cGxhbg=="} },
			func(d *daemon, _ seeded) bool {
				var list []work.ItemAttachment
				must(d.t, json.Unmarshal(d.run("item.attachments", args{"key": "FAKE-2"}).Data, &list))
				v := d.view("FAKE-2")
				return len(list) == 1 && list[0].Name == "plan.pdf" && list[0].Size == 4 && len(v.Attachments) == 1
			}, "FAKE-2", "files", []string{"i2 attach plan.pdf"}, false},
		{"set the epic", "item.setEpic", func(seeded) args { return args{"key": "FAKE-2", "epic": "Checkout"} }, inEpic,
			"FAKE-2", "epic", []string{"i2 epic {epic}"}, true},
		{"add to an epic", "epic.addItems", func(seeded) args { return args{"epic": "Checkout", "keys": []string{"FAKE-2"}} }, inEpic,
			"FAKE-2", "epic", []string{"i2 epic {epic}"}, true},
		{"remove from an epic", "epic.removeItems", func(seeded) args { return args{"project": "FAKE", "keys": []string{"FAKE-1"}} },
			func(d *daemon, s seeded) bool {
				return d.view("FAKE-1").Epic == "" && d.epic(s.epic).Progress.Total == 0
			},
			"FAKE-1", "epic", []string{"i1 epic "}, true},
		{"change an epic", "epic.update", func(s seeded) args { return args{"epic": s.epic, "title": "Pay faster"} },
			func(d *daemon, s seeded) bool { return d.epic(s.epic).Title == "Pay faster" }, "epic", "title",
			[]string{"{epic} edit"}, true},
		{"close an epic", "epic.close", func(s seeded) args { return args{"epic": s.epic} },
			func(d *daemon, s seeded) bool { return d.epic(s.epic).State == "done" }, "epic", "state",
			[]string{"{epic} edit"}, true},
		{"post an epic update", "epic.update", func(s seeded) args { return args{"epic": s.epic, "health": "at_risk"} },
			func(d *daemon, s seeded) bool { return d.epic(s.epic).Health == "at_risk" }, "epic", "health",
			[]string{"{epic} post Health: At risk"}, false},
		{"accept", "intake.accept", intake(args{"comment": "Yes."}), gone, "", "", []string{"{work} Yes.", "{intake} accept"}, false},
		{"decline", "intake.decline", intake(nil), gone, "", "", []string{"{intake} decline"}, false},
		{"snooze", "intake.snooze", intake(nil), gone, "", "", []string{"{intake} snooze"}, false},
		{"merge", "intake.merge", intake(args{"of": "FAKE-2"}), gone, "", "", []string{"{intake} duplicate"}, false},
		{"edit in the intake", "intake.edit", intake(args{"priority": "high"}),
			func(d *daemon, _ seeded) bool { return len(d.intake()) == 1 }, "", "", []string{"{intake} update"}, true},
	} {
		for _, lost := range []bool{false, true} {
			t.Run(row.name+map[bool]string{false: " with no answer", true: " with a lost answer"}[lost], func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					d := newDaemon(t, 0)
					s := d.seed()
					ids := strings.NewReplacer("{epic}", s.epic, "{intake}", s.intake, "{work}", s.work)
					var want []string
					for _, w := range row.writes {
						want = append(want, ids.Replace(w))
					}
					d.view("FAKE-1") // the relations loaded before
					d.view("FAKE-2")
					d.silence(!lost)
					d.tracker.set(func() { d.tracker.lost = lost })
					start := time.Now()
					d.does(row.action, row.args(s), noAnswer)
					if waited := time.Since(start); waited > 2*time.Second {
						t.Errorf("the command waited %s", waited)
					}
					mark := func() *work.Unsent {
						if row.on == "epic" {
							return d.epic(s.epic).Unsent
						}
						return d.view(row.on).Unsent
					}
					if !row.shows(d, s) || row.on != "" && !marked(mark(), row.field) {
						t.Error("the read does not show the change")
					}
					d.silence(false)
					d.tracker.set(func() { d.tracker.lost = false })
					later()
					if lost && row.again {
						want = append(want, want...)
					}
					if got := d.writes(); !slices.Equal(got, want) || d.kept() != 0 {
						t.Errorf("writes %q, want %q, %d documents", got, want, d.kept())
					}
					if !row.shows(d, s) || row.on != "" && mark() != nil { // no read of the project came after the send
						t.Error("after the send, the read does not show the change")
					}
				})
			})
		}
	}
}

func TestUnsentKindsRefused(t *testing.T) {
	const reason = "You cannot do this."
	for _, row := range []struct {
		name, action string
		args         func(seeded) args
		text, now    string
	}{
		{"relation", "item.relate", func(seeded) args { return args{"key": "FAKE-2", "kind": "blockedBy", "other": "FAKE-1"} },
			"blocked by FAKE-1", ""},
		{"epic link", "item.setEpic", func(seeded) args { return args{"key": "FAKE-2", "epic": "Checkout"} },
			"epic Checkout", "The epic is None again."},
		{"epic state", "epic.update", func(s seeded) args { return args{"epic": s.epic, "state": "paused"} },
			"state to paused", "The state is planned again."},
		{"triage", "intake.decline", func(s seeded) args { return args{"project": "FAKE", "id": s.intake} }, "decline", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newDaemon(t, 0)
				s := d.seed()
				d.silence(true)
				d.does(row.action, row.args(s), noAnswer)
				d.tracker.set(func() { d.tracker.refuse = func(string) error { return vendors.Vendor("409", reason) } })
				d.silence(false)
				later()
				why := reason
				if row.name == "triage" {
					why = "Could not decline: " + reason
				}
				last := d.rows.last()
				if last.Kind != "item.change_refused" || last.Summary != "Refused: "+row.text+". "+why {
					t.Errorf("row %+v", last)
				}
				var u *work.Unsent
				switch row.name {
				case "triage": // no page shows it: the item is in the intake again
					if len(d.intake()) != 1 || d.kept() != 0 {
						t.Errorf("%d intake items, %d documents", len(d.intake()), d.kept())
					}
					return
				case "epic state":
					u = d.epic(s.epic).Unsent
				default:
					u = d.view("FAKE-2").Unsent
				}
				if u == nil || len(u.Refused) != 1 || u.Refused[0].Text != row.text || u.Refused[0].Now != row.now {
					t.Fatalf("%+v", u)
				}
				if v := d.view("FAKE-2"); len(v.Relations) != 0 || v.Epic != "" {
					t.Errorf("the change stays in view: %+v %q", v.Relations, v.Epic)
				}
				drop := args{"key": "FAKE-2", "change": u.Refused[0].ID}
				name := "FAKE-2"
				if row.name == "epic state" {
					drop, name = args{"epic": s.epic, "change": u.Refused[0].ID}, "Checkout"
				}
				d.does("item.dropChange", drop, "Deleted the change of "+name+".")
				if d.kept() != 0 {
					t.Errorf("%d documents", d.kept())
				}
			})
		})
	}
}

// The store keeps the bytes of a file that waits, and the clean takes them after the send.
func TestUnsentFileBytes(t *testing.T) {
	later25 := time.Now().Add(25 * time.Hour) // the real clock: the files have real times
	synctest.Test(t, func(t *testing.T) {
		d := newDaemon(t, 0)
		d.silence(true)
		d.does("item.attach", args{"key": "FAKE-2", "name": "plan.pdf", "data": "cGxhbg=="}, noAnswer)
		d.clock.Store(later25.Unix())
		clean := d.tickets.Module().Jobs[0].Run
		must(t, clean(t.Context()))
		body, name, err := work.NewImages(d.board, nil).Open(t.Context(), "FAKE-2", d.view("FAKE-2").Attachments[0].ID)
		must(t, err)
		got, err := io.ReadAll(body)
		must(t, errors.Join(err, body.Close()))
		if string(got) != "plan" || name != "plan.pdf" {
			t.Errorf("%q %q", name, got)
		}
		d.silence(false)
		later()
		d.clock.Store(later25.Add(25 * time.Hour).Unix()) // the try read the bytes, and gave them a new time
		must(t, clean(t.Context()))
		keeper, err := d.board.Keeper(t.Context())
		must(t, err)
		sum := sha256.Sum256([]byte("plan"))
		if has, err := keeper.HasBytes(t.Context(), hex.EncodeToString(sum[:])); has || err != nil {
			t.Errorf("the bytes stay: %v", err)
		}
		if len(d.writes()) != 1 {
			t.Errorf("writes %q", d.writes())
		}
	})
}

package automation_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/automation"
	"github.com/oversire/cli/capture"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/builtin/builtintest"
	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

// logLines counts the log lines that hold a text.
type logLines struct {
	mu  sync.Mutex
	all []string
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all = append(l.all, string(p))
	return len(p), nil
}

func (l *logLines) with(text string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(slices.DeleteFunc(slices.Clone(l.all), func(s string) bool { return !strings.Contains(s, text) }))
}

func TestRunner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		looks := map[string]int{}
		look := func(name string) {
			mu.Lock()
			defer mu.Unlock()
			looks[name]++
		}
		check := func(step string, fast, slow int) {
			t.Helper()
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			if fast >= 0 && looks["fast"] != fast || looks["slow"] != slow {
				t.Errorf("%s: fast %d, slow %d", step, looks["fast"], looks["slow"])
			}
		}
		release, lines := make(chan struct{}), &logLines{}
		r := automation.NewRunner(slog.New(slog.NewTextHandler(lines, nil)),
			automation.Job{Name: "fast", Look: func(context.Context) error { look("fast"); return errors.New("boom") }},
			automation.Job{Name: "slow", Look: func(ctx context.Context) error {
				look("slow")
				select {
				case <-release:
				case <-ctx.Done():
				}
				return nil
			}})
		ctx, cancel := context.WithCancel(t.Context())
		done, start := make(chan error), time.Now()
		go func() { done <- r.Run(ctx) }()
		check("start", 1, 1)
		for range 10 {
			r.Wake()
		}
		release <- struct{}{}
		check("ten bells in one look", -1, 2)
		release <- struct{}{}
		check("no more", -1, 2)
		synctest.Wait()
		mu.Lock()
		before := looks["fast"]
		mu.Unlock()
		time.Sleep(3 * time.Minute) // the slow job is in its look
		check("each minute", before+3, 3)
		if n := lines.with("boom"); n != 1 {
			t.Errorf("log lines in the first hour: %d", n)
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if n := lines.with("boom"); n != 2 {
			t.Errorf("log lines after an hour: %d", n)
		}
		cancel()
		if err := <-done; err != nil || !r.Since().Equal(start) {
			t.Errorf("run: %v, since %v", err, r.Since())
		}
	})
}

// abs makes a Unix path of a test absolute on each system.
func abs(path string) string {
	out, _ := filepath.Abs(path)
	return out
}

type vendors struct{ p provider.Provider }

func (v vendors) Provider(context.Context, wire.AccountID) (provider.Provider, error) {
	return v.p, nil
}
func (vendors) Name(string) string          { return "Fake" }
func (vendors) Emitted(string, string) bool { return false }

type noSettingsRows struct{}

func (noSettingsRows) Add(context.Context, wire.EventDraft) {}

type rows struct{ got []wire.EventDraft }

func (r *rows) Append(_ context.Context, ds []wire.EventDraft) ([]wire.Event, error) {
	r.got = append(r.got, ds...)
	return nil, nil
}

// tracker is the fake tracker with a review status. fail is the answer of each status write.
type tracker struct {
	*providertest.FakeTracker
	fail   error
	writes int // of items and epics
	blocks int // the writes that changed a block
	extra  []provider.StatusOption
}

func (t *tracker) Statuses(ctx context.Context, p wire.ProjectRef) ([]provider.StatusOption, error) {
	list, err := t.FakeTracker.Statuses(ctx, p)
	return append(append(list, t.extra...), provider.StatusOption{ID: "review", Name: "In Review", Group: "started"}), err
}

func (t *tracker) SetBlock(ctx context.Context, i wire.ItemRef, markdown string) (bool, error) {
	changed, err := t.FakeTracker.SetBlock(ctx, i, markdown)
	if changed {
		t.blocks++
	}
	return changed, err
}

func (t *tracker) Update(ctx context.Context, i wire.ItemRef, p wire.ItemPatch) error {
	t.writes++
	if t.fail != nil {
		return t.fail
	}
	return t.FakeTracker.Update(ctx, i, p)
}

func (t *tracker) UpdateEpic(ctx context.Context, e provider.Epic, p provider.EpicPatch) (provider.Epic, error) {
	t.writes++
	if t.fail != nil {
		return provider.Epic{}, t.fail
	}
	return t.FakeTracker.UpdateEpic(ctx, e, p)
}

// source is a tracker that the rig reads into the docs.
type source interface {
	provider.Tracker
	provider.EpicTracker
}

type rig struct {
	t         *testing.T
	f         *tracker
	src       source
	p         wire.ProjectRef
	board     *work.Board
	docs      *docs.Book
	settings  *settings.Book
	writer    *capture.Writer
	rows      *rows
	app, data string
	now       time.Time
	since     time.Time
	owns      bool
	oplog     *fleet.Records
	vendor    *vendors
	bindings  *binding.Index
	binds     *binding.Binder
}

// newRig has the fake project. FAKE-1 is in progress and has the open sub-item FAKE-3.
func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	r := &rig{t: t, rows: &rows{}, app: filepath.Join(dir, "app"), data: filepath.Join(dir, "data"), owns: true,
		now: time.Date(2026, 10, 1, 11, 0, 0, 0, time.UTC), since: time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)}
	clock := func() time.Time { return r.now }
	m, err := mirror.Open(filepath.Join(dir, "mirror.db"), clock)
	r.must(err)
	t.Cleanup(func() { m.Close() })
	oplog, err := fleet.Open(filepath.Join(dir, "store.db"), store.Shapes(), clock)
	r.must(err)
	t.Cleanup(func() { oplog.Close() })
	r.oplog = oplog
	r.settings, err = settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: noSettingsRows{}})
	r.must(err)
	r.f = &tracker{FakeTracker: providertest.NewFakeTracker()}
	r.f.Caps = append(r.f.Caps, provider.CapEpics)
	r.src = r.f
	projects, err := r.f.Projects(t.Context())
	r.must(err)
	r.p = projects[0].Ref
	r.status("i1", "doing")
	_, err = r.f.Create(t.Context(), r.p, provider.ItemDraft{Title: "A part", Status: "todo", Parent: "i1"})
	r.must(err)
	r.docs = docs.New(docs.Config{Store: m, Now: clock})
	r.writer = capture.NewWriter(r.rows, nil, nil, "mbp", "fritz@example.com", nil)
	r.vendor = &vendors{r.f}
	r.board = work.NewBoard(work.Options{Docs: r.docs, Vendors: r.vendor, Settings: r.settings, Store: oplog, Rows: r.writer,
		Machine: func() string { return "mbp" }, Now: clock,
		Refresh: func(context.Context, wire.VendorRefresh) (wire.VendorRefreshAnswer, error) {
			return wire.VendorRefreshAnswer{}, nil
		}})
	r.poll()
	return r
}

func (r *rig) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

// status writes the status of an item as a person does it in the tracker.
func (r *rig) status(id, status string) {
	r.t.Helper()
	r.must(r.f.FakeTracker.Update(r.t.Context(), wire.ItemRef{Project: r.p, ID: id}, wire.ItemPatch{Status: &status}))
}

// poll reads the tracker into the docs, one minute later.
func (r *rig) poll() {
	r.t.Helper()
	ctx := r.t.Context()
	r.now = r.now.Add(time.Minute)
	projects, err := r.src.Projects(ctx)
	r.must(err)
	statuses, err := r.src.Statuses(ctx, r.p)
	r.must(err)
	items, err := r.src.Items(ctx, r.p, time.Time{}, 100)
	r.must(err)
	index, err := r.src.Index(ctx, r.p)
	r.must(err)
	epics, err := r.src.Epics(ctx, r.p)
	r.must(err)
	r.must(r.docs.PutProject(ctx, poll.TrackerRead{Summary: projects[0], StatusOptions: statuses, Items: items, Index: index,
		Epics: epics, FetchedAt: r.now}, nil))
	r.board.Changed()
}

// builtin moves the rig to the built-in tracker with the project APP. It gives APP-1, which has the open sub-item APP-2,
// and the status ids by name.
func (r *rig) builtin() (builtintest.Tracker, wire.ItemRef, map[string]string) {
	r.t.Helper()
	ctx := r.t.Context()
	home, _, _, _ := builtintest.Open(r.t, "APP")
	r.src, r.vendor.p = home.(source), home
	projects, err := home.Projects(ctx)
	r.must(err)
	r.p = projects[0].Ref
	parent, err := home.Create(ctx, r.p, provider.ItemDraft{Title: "A door", BodyMarkdown: "The text."})
	r.must(err)
	_, err = home.Create(ctx, r.p, provider.ItemDraft{Title: "A part", Parent: parent.ID})
	r.must(err)
	list, err := home.Statuses(ctx, r.p)
	r.must(err)
	ids := map[string]string{}
	for _, s := range list {
		ids[s.Name] = s.ID
	}
	r.poll()
	return home, parent, ids
}

// deps are new for each call, as after a restart: the memory is in its files.
func (r *rig) deps() automation.Deps {
	return automation.Deps{Board: r.board, Since: func() time.Time { return r.since }, Settings: r.settings,
		Memory: automation.NewMemory(filepath.Join(r.data, "automation"), store.NewAdopter(r.app, filepath.Join(r.data, "adopted.json"))),
		Owns:   func() bool { return r.owns }, Now: func() time.Time { return r.now }, Log: slog.Default()}
}

// appFile writes a file of the app, with a time that is later than the take before.
func (r *rig) appFile(name, body string, age time.Duration) {
	r.t.Helper()
	path := filepath.Join(r.app, name)
	r.must(os.MkdirAll(r.app, 0o700))
	r.must(os.WriteFile(path, []byte(body), 0o600))
	at := time.Now().Add(-age)
	r.must(os.Chtimes(path, at, at))
}

// lose removes a memory file, as on a new home.
func (r *rig) lose(name string) error {
	return os.Remove(filepath.Join(r.data, "automation", name+".json"))
}

func (r *rig) memory(name string) string {
	data, _ := os.ReadFile(filepath.Join(r.data, "automation", name+".json"))
	return string(data)
}

func (r *rig) eventRows() []wire.EventDraft {
	r.t.Helper()
	r.writer.Flush(r.t.Context())
	r.must(providertest.EventRows(r.rows.got))
	return r.rows.got
}

func TestParentGuard(t *testing.T) {
	look := func(r *rig) error { return automation.NewParentGuard(r.deps()).Look(r.t.Context()) }
	// close is one look with the parent open, a close by a person, and the look after it.
	closeIt := func(r *rig) error {
		r.must(look(r))
		r.status("i1", "done")
		r.poll()
		return look(r)
	}
	// apple is a date of a file of the app: the seconds since 2001. This one is 2026-09-30.
	const apple = "812419200"
	for _, c := range []struct {
		name             string
		run              func(r *rig) error
		status           string // of FAKE-1 at the end
		writes, comments int
		marks            []string // the items with a reopen mark
		fails            bool
	}{
		{name: "a close with open sub-items goes back to the last open state", run: closeIt, status: "doing", writes: 1, comments: 1, marks: []string{"i1"}},
		{name: "a second close stays, also after a restart", status: "done", writes: 1, comments: 1, marks: []string{"i1"}, run: func(r *rig) error {
			r.must(closeIt(r))
			r.status("i1", "done")
			r.poll()
			return look(r)
		}},
		{name: "the mark ends when the item is finished", status: "done", writes: 1, comments: 1, run: func(r *rig) error {
			r.must(closeIt(r))
			r.status("i3", "done")
			r.status("i1", "done")
			r.poll()
			return look(r)
		}},
		{name: "a close of 8 days ago", status: "done", run: func(r *rig) error {
			r.status("i1", "done")
			r.poll()
			r.now = r.now.Add(8 * 24 * time.Hour)
			return look(r)
		}},
		{name: "the setting is off", status: "done", run: func(r *rig) error {
			_, err := r.settings.Edit(r.t.Context(), server.Who{Type: wire.ActorHuman}, settings.Projects, func(v map[string]any) error {
				v["reopenOpenParents"] = false
				return nil
			})
			r.must(err)
			return closeIt(r)
		}},
		{name: "no ownership", status: "done", run: func(r *rig) error {
			r.owns = false
			return closeIt(r)
		}},
		{name: "data from before the start", status: "done", run: func(r *rig) error {
			r.since = r.now.Add(time.Hour)
			return closeIt(r)
		}},
		{name: "a last state that is gone gives the first started state", status: "doing", writes: 1, comments: 1, marks: []string{"i1"}, run: func(r *rig) error {
			r.status("i1", "gone")
			r.poll()
			return closeIt(r)
		}},
		{name: "the live item has another state", status: "todo", run: func(r *rig) error {
			r.status("i1", "done")
			r.poll()
			r.status("i1", "todo")
			return look(r)
		}},
		{name: "a refusal of the tracker removes the mark", status: "done", writes: 1, fails: true, run: func(r *rig) error {
			r.f.fail = &provider.Error{Kind: provider.ErrForbidden}
			return closeIt(r)
		}},
		{name: "a time-out keeps the mark", status: "done", writes: 1, marks: []string{"i1"}, fails: true, run: func(r *rig) error {
			r.f.fail = provider.Transport(context.DeadlineExceeded)
			return closeIt(r)
		}},
		{name: "the old file of the app gives the last open state", status: "todo", writes: 1, comments: 1, marks: []string{"i1"}, run: func(r *rig) error {
			r.appFile("parent-guard.json", `{"lastOpen":{"i1":"todo"},"reopened":{}}`, 0)
			r.status("i1", "done")
			r.poll()
			return look(r)
		}},
		{name: "a mark of the app", status: "done", marks: []string{"i1"}, run: func(r *rig) error {
			r.appFile("parent-guard.json", `{"reopened":{"i1":`+apple+`}}`, 0)
			return closeIt(r)
		}},
		{name: "a newer file of the app after a roll back adds its marks and removes none", status: "doing", writes: 1, comments: 1, marks: []string{"i1", "i9"}, run: func(r *rig) error {
			r.appFile("parent-guard.json", `{}`, time.Hour)
			r.must(closeIt(r))
			r.appFile("parent-guard.json", `{"reopened":{"i9":`+apple+`}}`, 0)
			return look(r)
		}},
		{name: "a bad memory file stops the job", status: "done", fails: true, run: func(r *rig) error {
			r.must(os.MkdirAll(filepath.Join(r.data, "automation"), 0o700))
			r.must(os.WriteFile(filepath.Join(r.data, "automation", "guard.json"), []byte("{"), 0o600))
			r.status("i1", "done")
			r.poll()
			err := look(r)
			if err == nil || !strings.Contains(err.Error(), "guard.json") {
				r.t.Errorf("error: %v", err)
			}
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			if err := c.run(r); (err != nil) != c.fails {
				t.Errorf("error: %v", err)
			}
			ref := wire.ItemRef{Project: r.p, ID: "i1"}
			item, err := r.f.Item(t.Context(), ref)
			r.must(err)
			comments, err := r.f.Comments(t.Context(), ref)
			r.must(err)
			if item.StatusOptionID != c.status || r.f.writes != c.writes || len(comments) != c.comments {
				t.Errorf("status %s, writes %d, comments %v", item.StatusOptionID, r.f.writes, comments)
			}
			for _, id := range []string{"i1", "i9"} {
				_, after, _ := strings.Cut(r.memory("guard"), `"reopened"`)
				if got := strings.Contains(after, `"`+id+`"`); got != slices.Contains(c.marks, id) {
					t.Errorf("mark of %s: %v in %s", id, got, r.memory("guard"))
				}
			}
			var reopens []wire.EventDraft
			for _, row := range r.eventRows() {
				if row.Actor == "parent-guard" {
					reopens = append(reopens, row)
				}
			}
			if len(reopens) != c.comments {
				t.Fatalf("rows: %+v", reopens)
			}
			if c.comments == 0 {
				return
			}
			row := reopens[0]
			name := "In Progress" // the state that the guard reopens to
			if c.status == "todo" {
				name = "Todo"
			}
			if row.Kind != "item.state_changed" || row.ActorType != wire.ActorSystem || row.Item != "FAKE-1" ||
				row.Summary != "Done → "+name+": 1 sub-item is open" || !strings.Contains(string(row.Payload), `"reason":"open-sub-items"`) {
				t.Errorf("row: %+v %s", row, row.Payload)
			}
			want := "OverSire moved this item back to " + name + ". 1 sub-item is open: FAKE-3. Close it first, or close this item again to keep it Done."
			if comments[0].Body != want {
				t.Errorf("comment: %q", comments[0].Body)
			}
		})
	}
}

// The guard reopens a parent of the built-in tracker, and its comment tells why.
func TestParentGuardBuiltin(t *testing.T) {
	r := newRig(t)
	home, parent, ids := r.builtin()
	for _, name := range []string{"In Progress", "Done"} {
		id := ids[name]
		r.must(home.Update(t.Context(), parent, wire.ItemPatch{Status: &id}))
		r.poll()
		r.must(automation.NewParentGuard(r.deps()).Look(t.Context()))
	}
	item, err := home.Item(t.Context(), parent)
	r.must(err)
	comments, err := home.Comments(t.Context(), parent)
	r.must(err)
	if item.StatusOptionID != ids["In Progress"] || len(comments) != 1 || !strings.Contains(comments[0].Body, "1 sub-item is open: APP-2") {
		t.Errorf("status %s, comments %+v", item.StatusOptionID, comments)
	}
}

func TestEpicClose(t *testing.T) {
	look := func(r *rig) error { return automation.NewEpicClose(r.deps()).Look(r.t.Context()) }
	ready := func(r *rig) error { // the only item of the epic is done
		r.status("i3", "done")
		r.poll()
		return look(r)
	}
	openAgain := func(r *rig, epic provider.Epic) { // a person opens the epic
		state := provider.EpicActive
		_, err := r.f.FakeTracker.UpdateEpic(r.t.Context(), epic, provider.EpicPatch{State: &state})
		r.must(err)
		r.poll()
	}
	for _, c := range []struct {
		name   string
		run    func(r *rig, epic provider.Epic) error
		state  provider.EpicState
		writes int
		marked bool
		fails  bool
	}{
		{name: "an epic with all items done", run: func(r *rig, _ provider.Epic) error { return ready(r) }, state: provider.EpicDone, writes: 1, marked: true},
		{name: "one item open", run: func(r *rig, _ provider.Epic) error { return look(r) }, state: provider.EpicActive},
		{name: "no items", state: provider.EpicActive, run: func(r *rig, _ provider.Epic) error {
			r.must(r.f.SetEpic(r.t.Context(), wire.ItemRef{Project: r.p, ID: "i3"}, ""))
			return ready(r)
		}},
		{name: "a person opened it again, also after a restart", state: provider.EpicActive, writes: 1, marked: true, run: func(r *rig, e provider.Epic) error {
			r.must(ready(r))
			openAgain(r, e)
			return look(r)
		}},
		{name: "an item opens and closes again", state: provider.EpicDone, writes: 2, marked: true, run: func(r *rig, e provider.Epic) error {
			r.must(ready(r))
			openAgain(r, e)
			r.status("i3", "todo")
			r.poll()
			r.must(look(r))
			return ready(r)
		}},
		{name: "the switch of the project is off", state: provider.EpicActive, run: func(r *rig, _ provider.Epic) error {
			r.must(r.settings.EditProject(r.t.Context(), server.Who{Type: wire.ActorHuman}, "FAKE", func(project, _ map[string]any) ([]string, error) {
				project["closeDoneEpics"] = false
				return []string{"epicAutoClose"}, nil
			}))
			return ready(r)
		}},
		{name: "a refusal of the tracker removes the mark", state: provider.EpicActive, writes: 1, fails: true, run: func(r *rig, _ provider.Epic) error {
			r.f.fail = &provider.Error{Kind: provider.ErrForbidden}
			return ready(r)
		}},
		{name: "a time-out keeps the mark", state: provider.EpicActive, writes: 1, marked: true, fails: true, run: func(r *rig, _ provider.Epic) error {
			r.f.fail = provider.Transport(context.DeadlineExceeded)
			return ready(r)
		}},
		{name: "a mark of the app", state: provider.EpicActive, marked: true, run: func(r *rig, e provider.Epic) error {
			r.appFile("epic-autoclose.json", `{"closed":{"`+r.p.StoreKey()+`/`+e.ID+`":812419200}}`, 0)
			return ready(r)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			epic, err := r.f.CreateEpic(t.Context(), r.p, provider.EpicDraft{Title: "The door", State: provider.EpicActive})
			r.must(err)
			r.must(r.f.SetEpic(t.Context(), wire.ItemRef{Project: r.p, ID: "i3"}, epic.ID))
			r.poll()
			if err := c.run(r, epic); (err != nil) != c.fails {
				t.Errorf("error: %v", err)
			}
			epics, err := r.f.Epics(t.Context(), r.p)
			r.must(err)
			marked := strings.Contains(r.memory("epics"), `"`+r.p.StoreKey()+`/`+epic.ID+`"`)
			if epics[0].State != c.state || r.f.writes != c.writes || marked != c.marked {
				t.Errorf("state %s, writes %d, memory %s", epics[0].State, r.f.writes, r.memory("epics"))
			}
			r.eventRows()
		})
	}
}

func TestMemory(t *testing.T) {
	newMemory := func(t *testing.T) *automation.Memory {
		dir := t.TempDir()
		return automation.NewMemory(filepath.Join(dir, "automation"), store.NewAdopter("", filepath.Join(dir, "adopted.json")))
	}
	old := newMemory(t)
	if err := old.Save("guard", map[string]int{"n": 1}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	for _, route := range old.Routes() {
		mux.HandleFunc(route.Pattern, func(w http.ResponseWriter, req *http.Request) {
			kind := wire.DeviceKind(req.Header.Get("Authorization")[len("Bearer "):]) // the token names the caller
			route.Handle(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Kind: string(kind)})))
		})
	}
	home, without := httptest.NewServer(mux), httptest.NewServer(http.NotFoundHandler())
	gone := httptest.NewServer(nil)
	gone.Close()
	t.Cleanup(home.Close)
	t.Cleanup(without.Close)
	for _, c := range []struct {
		name, base     string
		kind           wire.DeviceKind
		records        int
		offline, fails bool
	}{
		{name: "a copy to a new home", base: home.URL, kind: wire.DeviceDaemon, records: 1},
		{name: "only a daemon reads it", base: home.URL, kind: wire.DeviceCLI, fails: true},
		{name: "an old home with no route", base: without.URL, kind: wire.DeviceDaemon},
		{name: "a home that is off", base: gone.URL, kind: wire.DeviceDaemon, offline: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMemory(t)
			records, offline, err := m.TakeHome(t.Context(), c.base, string(c.kind))
			if records != c.records || offline != c.offline || (err != nil) != c.fails {
				t.Errorf("records %d, offline %v: %v", records, offline, err)
			}
			got := map[string]int{}
			if err := m.Load("guard", &got); err != nil || got["n"] != c.records {
				t.Errorf("memory: %v %v", got, err)
			}
		})
	}
}

package automation_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/automation"
	"github.com/oversire/cli/internal/flow/poll"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/builtin/builtintest"
	trackersource "github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

// abs makes a Unix path of a test absolute on each system.
func abs(path string) string {
	out, _ := filepath.Abs(path)
	return out
}

type fakeVendors struct {
	p     vendors.Adapter
	emits func(vendor, kind string) bool // nil: the vendor writes no row
}

func (v fakeVendors) Provider(context.Context, vendors.AccountID) (vendors.Adapter, error) {
	return v.p, nil
}
func (fakeVendors) Name(string) string { return "Fake" }
func (v fakeVendors) Emitted(vendor, kind string) bool {
	return v.emits != nil && v.emits(vendor, kind)
}

type noSettingsRows struct{}

func (noSettingsRows) Add(context.Context, event.Draft) {}

type rows struct{ got []event.Draft }

func (r *rows) Append(_ context.Context, ds []event.Draft) ([]event.Record, error) {
	r.got = append(r.got, ds...)
	return nil, nil
}

// tracker is the fake tracker with a review status. fail is the answer of each status write.
type tracker struct {
	*adaptertest.FakeTracker
	fail   error
	writes int // of items and epics
	blocks int // the writes that changed a block
	extra  []trackersource.StatusOption
}

func (t *tracker) Statuses(ctx context.Context, p session.ProjectRef) ([]trackersource.StatusOption, error) {
	list, err := t.FakeTracker.Statuses(ctx, p)
	return append(append(list, t.extra...), trackersource.StatusOption{ID: "review", Name: "In Review", Group: "started"}), err
}

func (t *tracker) SetBlock(ctx context.Context, i session.ItemRef, markdown string) (bool, error) {
	changed, err := t.FakeTracker.SetBlock(ctx, i, markdown)
	if changed {
		t.blocks++
	}
	return changed, err
}

func (t *tracker) Update(ctx context.Context, i session.ItemRef, p trackersource.ItemPatch) error {
	t.writes++
	if t.fail != nil {
		return t.fail
	}
	return t.FakeTracker.Update(ctx, i, p)
}

func (t *tracker) UpdateEpic(ctx context.Context, e trackersource.Epic, p trackersource.EpicPatch) (trackersource.Epic, error) {
	t.writes++
	if t.fail != nil {
		return trackersource.Epic{}, t.fail
	}
	return t.FakeTracker.UpdateEpic(ctx, e, p)
}

// source is a tracker that the rig reads into the docs.
type source interface {
	trackersource.Tracker
	trackersource.EpicTracker
}

type rig struct {
	t        *testing.T
	f        *tracker
	src      source
	p        session.ProjectRef
	board    *work.Board
	docs     *poll.Book
	settings *settings.Book
	writer   *session.Writer
	rows     *rows
	data     string
	now      time.Time
	since    time.Time
	owns     bool
	oplog    *fleet.Records
	vendor   *fakeVendors
	db       *corestore.DB // core.db, with the memory of the jobs
	bindings *binding.Index
	binds    *binding.Binder
	edit     func(*trackersource.TrackerRead) // changes what a poll reads
	log      *event.Log                       // of the built-in tracker
}

// newRig has the fake project. FAKE-1 is in progress and has the open sub-item FAKE-3.
func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	r := &rig{t: t, rows: &rows{}, data: filepath.Join(dir, "data"), owns: true,
		now: time.Date(2026, 10, 1, 11, 0, 0, 0, time.UTC), since: time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)}
	clock := func() time.Time { return r.now }
	m, err := corestore.Open(context.Background(), filepath.Join(dir, "telemetry.db"))
	r.must(err)
	t.Cleanup(func() { m.Close() })
	r.db = fleettest.DB(t, dir)
	oplog := fleet.NewRecords(r.db, webserver.RecordShapes(), clock)
	r.oplog = oplog
	r.settings, err = settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: noSettingsRows{}})
	r.must(err)
	r.f = &tracker{FakeTracker: adaptertest.NewFakeTracker()}
	r.f.Caps = append(r.f.Caps, trackersource.CapEpics)
	r.src = r.f
	projects, err := r.f.Projects(t.Context())
	r.must(err)
	r.p = projects[0].Ref
	r.status("i1", "doing")
	_, err = r.f.Create(t.Context(), r.p, trackersource.ItemDraft{Title: "A part", Status: "todo", Parent: "i1"})
	r.must(err)
	r.docs = poll.NewBook(poll.BookConfig{DB: m, Now: clock})
	r.writer = session.NewWriter(r.rows, nil, nil, "mbp", "fritz@example.com", nil)
	r.vendor = &fakeVendors{p: r.f}
	r.board = work.NewBoard(work.Options{Docs: r.docs, Vendors: r.vendor, Settings: r.settings, Store: oplog, Rows: r.writer,
		Machine: func() string { return "mbp" }, Now: clock,
		Refresh: func(context.Context, vendors.VendorRefresh) (vendors.VendorRefreshAnswer, error) {
			return vendors.VendorRefreshAnswer{}, nil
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
	r.must(r.f.FakeTracker.Update(r.t.Context(), session.ItemRef{Project: r.p, ID: id}, trackersource.ItemPatch{Status: &status}))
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
	read := trackersource.TrackerRead{Summary: projects[0], StatusOptions: statuses, Items: items, Index: index, Epics: epics, FetchedAt: r.now}
	if r.edit != nil {
		r.edit(&read)
	}
	r.must(r.docs.PutProject(ctx, read, nil))
	r.board.Changed()
}

// builtin moves the rig to the built-in tracker with the project APP. It gives APP-1, which has the open sub-item APP-2,
// and the status ids by name.
func (r *rig) builtin() (builtintest.Tracker, session.ItemRef, map[string]string) {
	r.t.Helper()
	ctx := r.t.Context()
	home, registry, _, log := builtintest.Open(r.t, "APP")
	r.src, r.vendor.p, r.log = home.(source), home, log
	r.vendor.emits = func(vendor, kind string) bool {
		d, _ := registry.Descriptor(vendor)
		return d.Emitted(kind)
	}
	projects, err := home.Projects(ctx)
	r.must(err)
	r.p = projects[0].Ref
	parent, err := home.Create(ctx, r.p, trackersource.ItemDraft{Title: "A door", BodyMarkdown: "The text."})
	r.must(err)
	_, err = home.Create(ctx, r.p, trackersource.ItemDraft{Title: "A part", Parent: parent.ID})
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

// deps are new for each call, as after a restart: the memory is in core.db.
func (r *rig) deps() automation.Deps {
	return automation.Deps{Board: r.board, Since: func() time.Time { return r.since }, Settings: r.settings,
		Memory: automation.NewMemory(r.db),
		Owns:   func() bool { return r.owns }, Now: func() time.Time { return r.now }, Log: slog.Default()}
}

// lose removes the memory of a job, as on a new home.
func (r *rig) lose(job string) error {
	return r.db.Docs("flow.jobs").Delete(r.t.Context(), job)
}

// memory gives the memory of a job; "" for none and for a damaged one.
func (r *rig) memory(job string) string {
	var data json.RawMessage
	_, _ = r.db.Docs("flow.jobs").Get(r.t.Context(), job, &data)
	return string(data)
}

// oldFile writes the memory file of a job as an old daemon did, then starts the daemon of now.
func (r *rig) oldFile(job, body string) {
	r.t.Helper()
	writeMemoryFile(r.t, r.data, job, body)
	r.must(automation.MoveState(r.t.Context(), r.data, r.db))
}

func (r *rig) eventRows() []event.Draft {
	r.t.Helper()
	r.writer.Flush(r.t.Context())
	r.must(adaptertest.EventRows(r.rows.got))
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
			_, err := r.settings.Edit(r.t.Context(), event.Actor{Type: event.ActorHuman}, settings.Projects, func(v map[string]any) error {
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
			r.f.fail = &vendors.Error{Kind: vendors.ErrForbidden}
			return closeIt(r)
		}},
		{name: "a time-out keeps the mark", status: "done", writes: 1, marks: []string{"i1"}, fails: true, run: func(r *rig) error {
			r.f.fail = vendors.Transport(context.DeadlineExceeded)
			return closeIt(r)
		}},
		{name: "a reopen of the old daemon does not come again after the copy", status: "done", marks: []string{"i1"}, run: func(r *rig) error {
			r.oldFile("guard", "{\n  \"lastOpen\": {\"i1\": \"doing\"},\n  \"reopened\": {\"i1\": \"2026-10-01T10:00:00Z\"}\n}\n")
			r.status("i1", "done")
			r.poll()
			return look(r)
		}},
		{name: "a bad memory file stops the job", status: "done", fails: true, run: func(r *rig) error {
			r.oldFile("guard", "{")
			r.status("i1", "done")
			r.poll()
			err := look(r)
			if err == nil || !strings.Contains(err.Error(), "the job guard") {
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
			ref := session.ItemRef{Project: r.p, ID: "i1"}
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
			var reopens []event.Draft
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
			if row.Kind != "item.state_changed" || row.ActorType != event.ActorSystem || row.Item != "FAKE-1" ||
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
		r.must(home.Update(t.Context(), parent, trackersource.ItemPatch{Status: &id}))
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
	// item sets the status of FAKE-3, then the job looks.
	item := func(r *rig, status string) error {
		r.status("i3", status)
		r.poll()
		return look(r)
	}
	set := func(r *rig, epic trackersource.Epic, state trackersource.EpicState) { // a person sets the state of the epic
		_, err := r.f.FakeTracker.UpdateEpic(r.t.Context(), epic, trackersource.EpicPatch{State: &state})
		r.must(err)
		r.poll()
	}
	add := func(r *rig, epic trackersource.Epic) error { // an open item comes into the epic, then the job looks
		ref, err := r.f.Create(r.t.Context(), r.p, trackersource.ItemDraft{Title: "More", Status: "todo"})
		r.must(err)
		r.must(r.f.SetEpic(r.t.Context(), ref, epic.ID))
		r.poll()
		return look(r)
	}
	off := func(r *rig) {
		r.must(r.settings.EditProject(r.t.Context(), event.Actor{Type: event.ActorHuman}, "FAKE", func(project, _ map[string]any) ([]string, error) {
			project["closeDoneEpics"] = false
			return []string{"epicAutoClose"}, nil
		}))
	}
	counts := func(r *rig, c trackersource.EpicCounts) {
		r.edit = func(read *trackersource.TrackerRead) { read.Epics[0].Counts = &c }
	}
	for _, c := range []struct {
		name     string
		run      func(r *rig, epic trackersource.Epic) error
		state    trackersource.EpicState
		writes   int
		marked   bool // the mark of the close
		reopened int  // the rows of a reopen
		fails    bool
	}{
		{name: "an epic with all items done", run: func(r *rig, _ trackersource.Epic) error { return ready(r) }, state: trackersource.EpicDone, writes: 1, marked: true},
		{name: "one item open", run: func(r *rig, _ trackersource.Epic) error { return look(r) }, state: trackersource.EpicActive},
		{name: "no items", state: trackersource.EpicActive, run: func(r *rig, _ trackersource.Epic) error {
			r.must(r.f.SetEpic(r.t.Context(), session.ItemRef{Project: r.p, ID: "i3"}, ""))
			return ready(r)
		}},
		{name: "a person opened it again, also after a restart", state: trackersource.EpicActive, writes: 1, marked: true, run: func(r *rig, e trackersource.Epic) error {
			r.must(ready(r))
			set(r, e, trackersource.EpicActive)
			return look(r)
		}},
		{name: "an item opens and closes again", state: trackersource.EpicDone, writes: 2, marked: true, run: func(r *rig, e trackersource.Epic) error {
			r.must(ready(r))
			set(r, e, trackersource.EpicActive)
			r.must(item(r, "todo"))
			return ready(r)
		}},
		{name: "an item opens after the automatic close", state: trackersource.EpicActive, writes: 2, reopened: 1, run: func(r *rig, _ trackersource.Epic) error {
			r.must(ready(r))
			return item(r, "todo")
		}},
		{name: "an open item is added after the close", state: trackersource.EpicActive, writes: 2, reopened: 1, run: func(r *rig, e trackersource.Epic) error {
			r.must(ready(r))
			return add(r, e)
		}},
		{name: "a closed epic with open items at the first look", state: trackersource.EpicDone, run: func(r *rig, e trackersource.Epic) error {
			set(r, e, trackersource.EpicDone)
			r.must(look(r))
			return look(r)
		}},
		{name: "a close by a person ends when the item closes and opens again", state: trackersource.EpicActive, writes: 1, reopened: 1, run: func(r *rig, e trackersource.Epic) error {
			set(r, e, trackersource.EpicDone)
			r.must(look(r))
			r.must(item(r, "done"))
			return item(r, "todo")
		}},
		{name: "an item that one read does not have is not new", state: trackersource.EpicDone, run: func(r *rig, e trackersource.Epic) error {
			set(r, e, trackersource.EpicDone)
			r.must(look(r))
			r.edit = func(read *trackersource.TrackerRead) {
				read.Items = slices.DeleteFunc(read.Items, func(i trackersource.Item) bool { return i.ID == "i3" })
				read.Index = slices.DeleteFunc(read.Index, func(i trackersource.ItemStub) bool { return i.ID == "i3" })
			}
			r.poll()
			r.must(look(r))
			r.edit = nil
			r.poll()
			return look(r)
		}},
		{name: "a canceled epic with a new open item", state: trackersource.EpicCanceled, run: func(r *rig, e trackersource.Epic) error {
			set(r, e, trackersource.EpicCanceled)
			r.must(look(r))
			return add(r, e)
		}},
		{name: "the switch of the project is off", state: trackersource.EpicActive, run: func(r *rig, _ trackersource.Epic) error {
			off(r)
			return ready(r)
		}},
		{name: "the switch is off for a done epic", state: trackersource.EpicDone, writes: 1, run: func(r *rig, _ trackersource.Epic) error {
			r.must(ready(r))
			off(r)
			r.must(look(r))
			return item(r, "todo")
		}},
		{name: "a daemon with no lease does not open", state: trackersource.EpicDone, writes: 1, run: func(r *rig, _ trackersource.Epic) error {
			r.must(ready(r))
			r.owns = false
			return item(r, "todo")
		}},
		{name: "a refusal of the reopen comes one time", state: trackersource.EpicDone, writes: 2, fails: true, run: func(r *rig, _ trackersource.Epic) error {
			r.must(ready(r))
			r.f.fail = &vendors.Error{Kind: vendors.ErrForbidden}
			err := item(r, "todo")
			r.must(look(r))
			return err
		}},
		{name: "no index: the list can miss items", state: trackersource.EpicActive, run: func(r *rig, _ trackersource.Epic) error {
			r.edit = func(read *trackersource.TrackerRead) { read.Index = nil }
			return ready(r)
		}},
		{name: "the vendor counts an open item", state: trackersource.EpicActive, run: func(r *rig, _ trackersource.Epic) error {
			counts(r, trackersource.EpicCounts{Total: 2, Done: 1})
			return ready(r)
		}},
		{name: "the list has an open item that the vendor does not count", state: trackersource.EpicActive, run: func(r *rig, _ trackersource.Epic) error {
			counts(r, trackersource.EpicCounts{Total: 1, Done: 1})
			r.poll()
			return look(r)
		}},
		{name: "a refusal of the tracker removes the mark", state: trackersource.EpicActive, writes: 1, fails: true, run: func(r *rig, _ trackersource.Epic) error {
			r.f.fail = &vendors.Error{Kind: vendors.ErrForbidden}
			return ready(r)
		}},
		{name: "a time-out keeps the mark", state: trackersource.EpicActive, writes: 1, marked: true, fails: true, run: func(r *rig, _ trackersource.Epic) error {
			r.f.fail = vendors.Transport(context.DeadlineExceeded)
			return ready(r)
		}},
		{name: "a close of the old daemon does not come again after the copy", state: trackersource.EpicActive, marked: true, run: func(r *rig, e trackersource.Epic) error {
			r.oldFile("epics", `{"closed":{"`+r.p.StoreKey()+`/`+e.ID+`":"2026-10-01T10:00:00Z"}}`)
			return ready(r)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			epic, err := r.f.CreateEpic(t.Context(), r.p, trackersource.EpicDraft{Title: "The door", State: trackersource.EpicActive})
			r.must(err)
			r.must(r.f.SetEpic(t.Context(), session.ItemRef{Project: r.p, ID: "i3"}, epic.ID))
			r.poll()
			if err := c.run(r, epic); (err != nil) != c.fails {
				t.Errorf("error: %v", err)
			}
			epics, err := r.f.Epics(t.Context(), r.p)
			r.must(err)
			var memory struct{ Closed map[string]string }
			if data := r.memory("epics"); data != "" {
				r.must(json.Unmarshal([]byte(data), &memory))
			}
			_, marked := memory.Closed[r.p.StoreKey()+"/"+epic.ID]
			if epics[0].State != c.state || r.f.writes != c.writes || marked != c.marked {
				t.Errorf("state %s, writes %d, memory %s", epics[0].State, r.f.writes, r.memory("epics"))
			}
			var reopens []event.Draft
			for _, row := range r.eventRows() {
				if strings.Contains(string(row.Payload), `"reason":"item-opened"`) {
					reopens = append(reopens, row)
				}
			}
			if len(reopens) != c.reopened {
				t.Fatalf("rows: %+v", reopens)
			}
			if c.reopened > 0 {
				row := reopens[0]
				if row.Kind != "epic.updated" || row.ActorType != event.ActorSystem || row.Actor != "epic-auto-close" ||
					!strings.HasPrefix(row.Summary, "The door updated: state. FAKE-") || !strings.HasSuffix(row.Summary, " is open.") {
					t.Errorf("row: %+v %s", row, row.Payload)
				}
			}
		})
	}
}

// At the built-in tracker the store writes the rows of the close and of the reopen, with their reasons.
func TestEpicCloseBuiltin(t *testing.T) {
	r := newRig(t)
	home, parent, ids := r.builtin()
	part := session.ItemRef{Project: r.p}
	items, err := home.Items(t.Context(), r.p, time.Time{}, 10)
	r.must(err)
	for _, i := range items {
		if i.ID != parent.ID {
			part.ID = i.ID
		}
	}
	epics := home.(source)
	epic, err := epics.CreateEpic(t.Context(), r.p, trackersource.EpicDraft{Title: "The door", State: trackersource.EpicActive})
	r.must(err)
	r.must(epics.SetEpic(t.Context(), part, epic.ID))
	for _, name := range []string{"Done", "Todo"} {
		id := ids[name]
		r.must(home.Update(t.Context(), part, trackersource.ItemPatch{Status: &id}))
		r.poll()
		r.must(automation.NewEpicClose(r.deps()).Look(t.Context()))
	}
	rows, err := r.log.Between(t.Context(), []string{"epic.closed", "epic.updated"}, time.Time{}, time.Now().Add(time.Hour), 10)
	r.must(err)
	var got []string
	for _, row := range rows {
		var p struct{ Reason string }
		r.must(json.Unmarshal(row.Payload, &p))
		got = append(got, row.Kind+" "+p.Reason)
	}
	slices.Sort(got)
	if want := []string{"epic.closed all-items-done", "epic.updated item-opened"}; !slices.Equal(got, want) || len(r.eventRows()) != 0 {
		t.Errorf("rows %v, and %+v", got, r.eventRows())
	}
}

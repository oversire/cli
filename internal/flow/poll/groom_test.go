package poll_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/poll"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/builtin/builtintest"
	"github.com/oversire/cli/internal/tracker/groom"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

// groomTracker is the fake groomTracker with the intake writes of a real one. It records each write.
type groomTracker struct {
	*adaptertest.FakeTracker
	keys    map[string]string // id → key
	notes   map[string][]source.Comment
	bodies  map[string]string // of the intake items
	parents map[string]string
	writes  []string
	fail    map[string]string // "comment FAKE-2" → "before" or "after" the write
	wrote   func(vendors.ItemRef)
}

func intakeID(id string) bool { return strings.HasPrefix(id, "w") }

// write runs one write. A failure "before" writes nothing. A failure "after" is a lost answer.
func (t *groomTracker) write(ref vendors.ItemRef, what, detail string, run func() error) error {
	name := what + " " + t.keys[ref.ID]
	fail := t.fail[name]
	if fail == "before" {
		return errors.New("Fake: no access.")
	}
	if err := run(); err != nil {
		return err
	}
	t.writes = append(t.writes, strings.TrimSpace(name+" "+detail))
	t.wrote(ref)
	if fail == "after" {
		return errors.New("Fake: no answer.")
	}
	return nil
}

func (t *groomTracker) Update(ctx context.Context, ref vendors.ItemRef, p source.ItemPatch) error {
	what, detail := "update", ""
	switch {
	case p.Status != nil:
		what, detail = "status", *p.Status
	case p.BodyMarkdown != nil:
		what = "body"
	case p.Parent != nil:
		what, detail = "parent", t.keys[*p.Parent]
	}
	return t.write(ref, what, detail, func() error { return t.FakeTracker.Update(ctx, ref, p) })
}

func (t *groomTracker) Comment(ctx context.Context, ref vendors.ItemRef, text string) error {
	first, _, _ := strings.Cut(text, "\n")
	return t.write(ref, "comment", first, func() error {
		if !intakeID(ref.ID) {
			return t.FakeTracker.Comment(ctx, ref, text)
		}
		t.notes[ref.ID] = append(t.notes[ref.ID], source.Comment{Body: text})
		return nil
	})
}

func (t *groomTracker) Comments(ctx context.Context, ref vendors.ItemRef) ([]source.Comment, error) {
	if intakeID(ref.ID) {
		return t.notes[ref.ID], nil
	}
	return t.FakeTracker.Comments(ctx, ref)
}

func (t *groomTracker) Relate(ctx context.Context, ref vendors.ItemRef, p source.RelationPatch) error {
	what, list := "relate", p.Add
	if len(p.Remove) > 0 {
		what, list = "unrelate", p.Remove
	}
	return t.write(ref, what, fmt.Sprintf("%s %s", list[0].Kind, t.keys[list[0].Item.ID]), func() error { return t.FakeTracker.Relate(ctx, ref, p) })
}

func (t *groomTracker) Triage(ctx context.Context, p vendors.ProjectRef, i source.IntakeItem, a source.IntakeAction) error {
	ref := vendors.ItemRef{Project: p, ID: i.WorkItemID}
	return t.write(ref, "triage", string(a.Kind), func() error {
		if a.Kind != "update" {
			return t.FakeTracker.Triage(ctx, p, i, a)
		}
		if a.Patch.BodyMarkdown != nil {
			t.bodies[ref.ID] = *a.Patch.BodyMarkdown
		}
		if a.Patch.Parent != nil {
			t.parents[ref.ID] = *a.Patch.Parent
		}
		if len(a.Relations) == 0 {
			return nil
		}
		return t.FakeTracker.Relate(ctx, ref, source.RelationPatch{Add: a.Relations})
	})
}

func (t *groomTracker) IntakeDetail(ctx context.Context, p vendors.ProjectRef, i source.IntakeItem) (source.IntakeDetail, error) {
	if body, ok := t.bodies[i.WorkItemID]; ok {
		return source.IntakeDetail{Body: body}, nil
	}
	return t.FakeTracker.IntakeDetail(ctx, p, i)
}

type groomVendors struct{ p vendors.Adapter }

func (v groomVendors) Provider(context.Context, vendors.AccountID) (vendors.Adapter, error) {
	return v.p, nil
}
func (groomVendors) Name(string) string          { return "Fake" }
func (groomVendors) Emitted(string, string) bool { return false }

type noRows struct{}

func (noRows) Add(context.Context, event.Draft) {}

type groomRows struct{ got []event.Draft }

func (r *groomRows) Append(_ context.Context, ds []event.Draft) ([]event.Record, error) {
	r.got = append(r.got, ds...)
	return nil, nil
}

func groomDevice() string { return "mbp" }

var groomPerson = event.Actor{Type: event.ActorHuman}

const groomBlock = "OverSire block ▾ (OverSire updates this part)\nAgent: claude\nOverSire block ▴"

// groomRig is the project FAKE: FAKE-1 is done, FAKE-2 and FAKE-3 are open, FAKE-4 and FAKE-6 are in the intake.
type groomRig struct {
	t        *testing.T
	f        *groomTracker
	p        source.Project
	items    map[string]vendors.ItemRef // by key
	statuses []source.StatusOption
	docs     *poll.Book
	board    *work.Board
	rows     *groomRows
	writer   *session.Writer
	reviews  *ai.Outputs
	db       *corestore.DB // core.db
	g        *groom.Groom
	acts     *webserver.ActionBook
	now      time.Time
	reads    int
	oplog    *fleet.Records
	settings *settings.Book
}

func newGroomRig(t *testing.T) *groomRig {
	t.Helper()
	dir := t.TempDir()
	r := &groomRig{t: t, rows: &groomRows{}, items: map[string]vendors.ItemRef{},
		now: time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC),
		statuses: []source.StatusOption{{ID: "todo", Name: "Todo", Group: "unstarted"}, {ID: "doing", Name: "In Progress", Group: "started"},
			{ID: "done", Name: "Done", Group: "completed"}, {ID: "dropped", Name: "Cancelled", Group: "cancelled"}},
		f: &groomTracker{FakeTracker: adaptertest.NewFakeTracker(), keys: map[string]string{}, notes: map[string][]source.Comment{},
			bodies: map[string]string{}, parents: map[string]string{}, fail: map[string]string{}}}
	ctx := t.Context()
	r.f.wrote = func(ref vendors.ItemRef) {
		// The clock of the daemon follows the tracker.
		if i, err := r.f.Item(ctx, ref); err == nil {
			r.now = i.UpdatedAt
		}
	}
	projects, err := r.f.Projects(ctx)
	r.must(err)
	r.p = projects[0]
	all, err := r.f.Items(ctx, r.p.Ref, time.Time{}, 100)
	r.must(err)
	for _, i := range all {
		r.keep(i.Ref(r.p.Ref))
	}
	two, body := r.items["FAKE-2"], "old two\n\n"+groomBlock
	r.must(r.f.FakeTracker.Update(ctx, two, source.ItemPatch{BodyMarkdown: &body}))
	r.create("Three", "old three", "")
	for _, title := range []string{"Four", "Six"} {
		ref, _, err := r.f.CreateIntake(ctx, r.p.Ref, source.ItemDraft{Title: title, BodyMarkdown: "old " + title})
		r.must(err)
		r.keep(ref)
	}
	m, err := corestore.Open(context.Background(), filepath.Join(dir, "telemetry.db"))
	r.must(err)
	t.Cleanup(func() { m.Close() })
	r.db = fleettest.DB(t, dir)
	oplog := fleet.NewRecords(r.db, webserver.RecordShapes(), time.Now)
	r.oplog = oplog
	set, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: noRows{}})
	r.must(err)
	r.settings = set
	clock := func() time.Time { return r.now }
	r.docs = poll.NewBook(poll.BookConfig{DB: m})
	r.writer = session.NewWriter(r.rows, nil, nil, "mbp", "fritz", nil)
	r.board = work.NewBoard(work.Options{Docs: r.docs, Vendors: groomVendors{r.f}, Settings: set, Rows: r.writer, Store: oplog, Machine: groomDevice, Now: clock,
		Refresh: func(context.Context, vendors.VendorRefresh) (vendors.VendorRefreshAnswer, error) {
			return vendors.VendorRefreshAnswer{}, nil
		}})
	r.reviews = ai.NewOutputs(fleet.NewCollection[ai.AIOutput](oplog, "ai-outputs", groomDevice), time.Now)
	r.g = groom.New(r.board, groom.NewJournal(r.db, clock), r.reviews)
	r.acts = webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
	r.acts.Add(r.g.Actions()...)
	r.publish()
	return r
}

func (r *groomRig) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *groomRig) keep(ref vendors.ItemRef) {
	r.items[ref.Key], r.f.keys[ref.ID] = ref, ref.Key
}

func (r *groomRig) create(title, body, parent string) vendors.ItemRef {
	r.t.Helper()
	ref, err := r.f.Create(r.t.Context(), r.p.Ref, source.ItemDraft{Title: title, BodyMarkdown: body, Parent: parent})
	r.must(err)
	r.keep(ref)
	return ref
}

func (r *groomRig) put(collection, id string, v any) {
	r.t.Helper()
	r.must(fleet.NewCollection[any](r.oplog, collection, groomDevice).Put(id, v))
}

// publish writes the snapshot of the project, as a poll does.
func (r *groomRig) publish() {
	r.t.Helper()
	ctx := r.t.Context()
	items, err := r.f.Items(ctx, r.p.Ref, time.Time{}, 1000)
	r.must(err)
	intake, err := r.f.Intake(ctx, r.p.Ref)
	r.must(err)
	r.reads++
	r.must(r.docs.PutProject(ctx, source.TrackerRead{Summary: r.p, StatusOptions: r.statuses, Items: items,
		Intake: append([]source.IntakeItem{}, intake...), FetchedAt: r.now.Add(time.Duration(r.reads) * time.Millisecond)}, nil))
	r.board.Changed()
}

func (r *groomRig) item(key string) source.Item {
	r.t.Helper()
	i, err := r.f.Item(r.t.Context(), r.items[key])
	r.must(err)
	return i
}

// pending gives the keys of the pending intake items.
func (r *groomRig) pending() string {
	r.t.Helper()
	list, err := r.f.Intake(r.t.Context(), r.p.Ref)
	r.must(err)
	keys := []string{}
	for _, i := range list {
		keys = append(keys, r.f.keys[i.WorkItemID])
	}
	return strings.Join(keys, " ")
}

func (r *groomRig) relations(key string) string {
	r.t.Helper()
	list, err := r.f.Relations(r.t.Context(), r.items[key])
	r.must(err)
	var out []string
	for _, x := range list {
		out = append(out, string(x.Kind)+" "+r.f.keys[x.Item.ID])
	}
	return strings.Join(out, ", ")
}

func (r *groomRig) run(id, args string, into any) error {
	r.t.Helper()
	a, err := r.acts.Run(r.t.Context(), id, webserver.Call{Who: event.Actor{Type: event.ActorHuman, Via: "web"}, Args: []byte(args)})
	if err != nil {
		return err
	}
	b, err := json.Marshal(a.Data)
	r.must(err)
	r.must(json.Unmarshal(b, into))
	return nil
}

type groomApplied struct {
	Outcome  groom.Outcome
	Undoable bool
}

// apply runs groom.apply as the review page does. more is more args, for example `,"begin":false`.
func (r *groomRig) apply(lines, more string) groomApplied {
	r.t.Helper()
	var out groomApplied
	r.must(r.run("groom.apply", `{"project":"FAKE","lines":[`+lines+`]`+more+`}`, &out))
	return out
}

func (r *groomRig) undo() (out groom.Undone, err error) {
	r.t.Helper()
	err = r.run("groom.undo", `{"project":"FAKE"}`, &out)
	return out, err
}

// events gives the "item: summary" of each row of a kind.
func (r *groomRig) events(kind string) []string {
	r.writer.Flush(r.t.Context())
	out := []string{}
	for _, d := range r.rows.got {
		if d.Kind == kind {
			out = append(out, d.Item+": "+d.Summary)
		}
	}
	return out
}

func groomLine(kind, keys, more string) string {
	return `{"kind":"` + kind + `","keys":["` + strings.ReplaceAll(keys, " ", `","`) + `"],"reason":"r"` + more + `}`
}

const groomReviewArg = `,"review":"2026-10-01T09:00:00.25Z"`

func (r *groomRig) saveReview() {
	r.must(r.reviews.Put("groom-review", r.p.Ref.StoreKey(), "", map[string]any{"at": "2026-10-01T09:00:00.25Z"}, 50))
}

func (r *groomRig) hasReview() bool {
	_, ok := r.reviews.Body("groom-review", r.p.Ref.StoreKey(), new(any))
	return ok
}

func TestGroom(t *testing.T) {
	done, obsolete := groomLine("done", "FAKE-2", `,"evidence":["commit a1","PR 2"]`), groomLine("obsolete", "FAKE-3", "")
	decline := groomLine("done", "FAKE-4", "")
	for _, tc := range []struct {
		name   string
		before func(*groomRig)
		lines  string
		more   string
		writes []string
		failed map[string]string
		vague  []string
		rows   []string
		check  func(*testing.T, *groomRig)
	}{
		{name: "done", lines: done,
			writes: []string{"comment FAKE-2 Done: r", "status FAKE-2 done"}, rows: []string{"FAKE-2: Done: r"},
			check: func(t *testing.T, r *groomRig) {
				comments, _ := r.f.Comments(t.Context(), r.items["FAKE-2"])
				if comments[0].Body != "Done: r\ncommit a1\nPR 2" {
					t.Error(comments[0].Body)
				}
				d := r.rows.got[0]
				if d.ActorType != event.ActorAgent || d.Actor != "groom" || d.Via != "web" || d.Project != "fake" ||
					string(d.Payload) != `{"evidence":["commit a1","PR 2"],"kind":"done"}` {
					t.Errorf("%+v %s", d, d.Payload)
				}
			}},
		{name: "merge keeps the block and closes the others", lines: groomLine("merge", "FAKE-2 FAKE-3 FAKE-4", `,"keep":"FAKE-2","description":" new two "`),
			writes: []string{"body FAKE-2",
				"relate FAKE-3 duplicate FAKE-2", "comment FAKE-3 Merged into FAKE-2 by Groom. r", "status FAKE-3 dropped",
				"triage FAKE-4 update", "comment FAKE-4 Merged into FAKE-2 by Groom. r", "triage FAKE-4 duplicate"},
			rows: []string{"FAKE-2: Merged into FAKE-2"},
			check: func(t *testing.T, r *groomRig) {
				if got := r.item("FAKE-2").Body; got != "new two\n\n"+groomBlock {
					t.Errorf("%q", got)
				}
				if got := r.pending(); got != "FAKE-6" {
					t.Error(got)
				}
			}},
		{name: "fold and relate", lines: groomLine("fold", "FAKE-3", `,"parent":"fake-2"`) + "," +
			groomLine("relate", "FAKE-2", `,"relation":{"kind":"blocked_by","key":"FAKE-3"}`),
			writes: []string{"parent FAKE-3 FAKE-2", "relate FAKE-2 blockedBy FAKE-3"},
			rows:   []string{"FAKE-3: Folded under fake-2", "FAKE-2: Related to FAKE-3"}},
		{name: "intake lines", lines: groomLine("fold", "FAKE-4", `,"parent":"FAKE-2"`) + "," +
			groomLine("relate", "FAKE-6", `,"relation":{"kind":"relates_to","key":"FAKE-2"}`) + "," + groomLine("obsolete", "FAKE-6", ""),
			writes: []string{"triage FAKE-4 update", "triage FAKE-4 accept", "triage FAKE-6 update", "comment FAKE-6 Obsolete: r", "triage FAKE-6 decline"},
			rows:   []string{"FAKE-4: Folded under FAKE-2", "FAKE-6: Related to FAKE-2", "FAKE-6: Obsolete: r"},
			check: func(t *testing.T, r *groomRig) {
				if got := r.pending(); got != "" {
					t.Error(got)
				}
			}},
		{name: "vague writes nothing", lines: groomLine("vague", "fake-3", ""), vague: []string{"FAKE-3"}},
		{name: "a failed line stops only that line", before: func(r *groomRig) { r.f.fail["comment FAKE-2"] = "before" },
			lines:  done + "," + obsolete,
			writes: []string{"comment FAKE-3 Obsolete: r", "status FAKE-3 dropped"},
			failed: map[string]string{"done:FAKE-2": "Fake: no access."}, rows: []string{"FAKE-3: Obsolete: r"}},
		{name: "try again writes what is not there", before: func(r *groomRig) {
			r.f.fail["status FAKE-2"] = "before"
			r.apply(done+","+obsolete, groomReviewArg)
			clear(r.f.fail)
		}, lines: done, more: groomReviewArg + `,"begin":false`, writes: []string{"status FAKE-2 done"}, rows: []string{"FAKE-2: Done: r"}},
		{name: "a second first apply writes nothing and keeps the old values", before: func(r *groomRig) {
			r.apply(done, groomReviewArg)
			r.publish()
		}, lines: done, more: groomReviewArg, rows: []string{"FAKE-2: Done: r"},
			check: func(t *testing.T, r *groomRig) {
				if _, err := r.undo(); err != nil || r.item("FAKE-2").StatusOptionID != "todo" {
					t.Error(err, r.item("FAKE-2").StatusOptionID)
				}
			}},
		{name: "a new review replaces the old values", before: func(r *groomRig) { r.apply(done, groomReviewArg) }, lines: obsolete,
			more:   `,"review":"2026-10-01T09:30:00Z"`,
			writes: []string{"comment FAKE-3 Obsolete: r", "status FAKE-3 dropped"}, rows: []string{"FAKE-3: Obsolete: r"},
			check: func(t *testing.T, r *groomRig) {
				out, err := r.undo()
				if err != nil || !slices.Equal(out.Undone, []string{"FAKE-3"}) || r.item("FAKE-2").StatusOptionID != "done" {
					t.Error(err, out)
				}
			}},
		{name: "a triaged intake item, with the intake of the page", before: func(r *groomRig) {
			r.f.fail["comment FAKE-4"] = "before"
			r.apply(decline, "")
			clear(r.f.fail)
			list, err := r.f.Intake(r.t.Context(), r.p.Ref)
			r.must(err)
			r.must(r.f.FakeTracker.Triage(r.t.Context(), r.p.Ref, list[0], source.IntakeAction{Kind: "accept"}))
			r.publish()
		}, lines: decline, more: `,"begin":false,"intake":{"FAKE-4":{"id":"in5","workItemId":"w4","name":"Four"}}`,
			writes: []string{"comment FAKE-4 Done: r"}, rows: []string{"FAKE-4: Done: r"}},
		{name: "a triaged intake item, from the tracker", before: func(r *groomRig) {
			r.apply(decline, "")
			r.publish()
		}, lines: decline, rows: []string{"FAKE-4: Done: r"}},
		{name: "a triaged intake item, from the review", before: func(r *groomRig) {
			r.must(r.reviews.Put("groom-review", r.p.Ref.StoreKey(), "", map[string]any{"at": "2026-10-01T09:00:00.25Z",
				"intake": map[string]any{"FAKE-9": map[string]any{"id": "in5", "workItemId": "w4", "name": "Four"}}}, 50))
		}, lines: groomLine("done", "FAKE-9", ""), writes: []string{"comment FAKE-4 Done: r", "triage FAKE-4 decline"},
			rows: []string{"FAKE-9: Done: r"}},
		{name: "no old values, no write", before: func(r *groomRig) {
			r.apply(groomLine("vague", "FAKE-2", ""), groomReviewArg)
			_, err := r.db.ExecContext(r.t.Context(), `CREATE TRIGGER stop BEFORE INSERT ON docs
				WHEN NEW.kind = 'tracker.groom' BEGIN SELECT RAISE(ABORT, 'stop'); END`)
			r.must(err)
		}, lines: done, more: groomReviewArg,
			failed: map[string]string{"done:FAKE-2": "OverSire cannot save the old values. Nothing changed."}},
		{name: "open sub-items", before: func(r *groomRig) {
			r.create("Child", "", r.items["FAKE-2"].ID)
			r.publish()
		}, lines: done, writes: []string{"comment FAKE-2 Done: r"},
			failed: map[string]string{"done:FAKE-2": "FAKE-2 has 1 open sub-item. Close it first."}},
		{name: "no closed status", before: func(r *groomRig) {
			r.statuses = r.statuses[:2]
			r.publish()
		}, lines: done, writes: []string{"comment FAKE-2 Done: r"}, failed: map[string]string{"done:FAKE-2": "The project has no closed state."}},
		{name: "keys that are not there", lines: groomLine("done", "FAKE-99", "") + "," + groomLine("fold", "FAKE-2", `,"parent":"NOPE-1"`),
			failed: map[string]string{"done:FAKE-99": "FAKE-99 is not in this Groom run.", "fold:FAKE-2": "NOPE-1 is not a loaded item."}},
		{name: "a written review goes", before: func(r *groomRig) { r.saveReview() }, lines: done, more: groomReviewArg,
			writes: []string{"comment FAKE-2 Done: r", "status FAKE-2 done"}, rows: []string{"FAKE-2: Done: r"},
			check: func(t *testing.T, r *groomRig) {
				if r.hasReview() {
					t.Error("the review stays")
				}
			}},
		{name: "a review with a failed line stays", before: func(r *groomRig) {
			r.saveReview()
			r.f.fail["comment FAKE-2"] = "before"
		}, lines: done, more: groomReviewArg, failed: map[string]string{"done:FAKE-2": "Fake: no access."},
			check: func(t *testing.T, r *groomRig) {
				if !r.hasReview() {
					t.Error("the review is gone")
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newGroomRig(t)
			if tc.before != nil {
				tc.before(r)
			}
			r.writer.Flush(t.Context())
			r.f.writes, r.rows.got = nil, nil
			out := r.apply(tc.lines, tc.more)
			if !slices.Equal(r.f.writes, tc.writes) {
				t.Errorf("writes: %q", r.f.writes)
			}
			if !maps.Equal(out.Outcome.Failed, tc.failed) || !slices.Equal(out.Outcome.Vague, tc.vague) {
				t.Errorf("outcome: %+v", out.Outcome)
			}
			if got := r.events(groom.KindGroomApplied); !slices.Equal(got, tc.rows) || len(out.Outcome.Written) != len(tc.rows) {
				t.Errorf("rows: %q, written: %q", got, out.Outcome.Written)
			}
			if tc.check != nil {
				tc.check(t, r)
			}
		})
	}
}

func TestUndo(t *testing.T) {
	done := groomLine("done", "FAKE-2", "")
	all := groomLine("merge", "FAKE-2 FAKE-3 FAKE-4", `,"keep":"FAKE-2","description":"new two"`) + "," + groomLine("fold", "FAKE-6", `,"parent":"FAKE-2"`)
	for _, tc := range []struct {
		name   string
		before func(*groomRig)
		undone []string
		left   []string
		failed []string
		err    string
		check  func(*testing.T, *groomRig)
	}{
		{name: "status, text, parent, triage and relation come back", before: func(r *groomRig) {
			r.apply(all+","+groomLine("fold", "FAKE-3", `,"parent":"FAKE-2"`), "")
		}, undone: []string{"FAKE-2", "FAKE-3", "FAKE-4", "FAKE-6"},
			check: func(t *testing.T, r *groomRig) {
				two, three := r.item("FAKE-2"), r.item("FAKE-3")
				if two.Body != "old two\n\n"+groomBlock || three.StatusOptionID != "todo" || three.ParentID != "" || r.relations("FAKE-3") != "" {
					t.Error(two.Body, three.StatusOptionID, three.ParentID, r.relations("FAKE-3"))
				}
				if r.pending() != "FAKE-4 FAKE-6" || r.f.parents[r.items["FAKE-6"].ID] != "" || r.relations("FAKE-4") != "" {
					t.Error(r.pending(), r.f.parents, r.relations("FAKE-4"))
				}
				comments, _ := r.f.Comments(t.Context(), r.items["FAKE-3"])
				if len(comments) != 2 || comments[1].Body != "Groom undone." {
					t.Error(comments)
				}
				if got := r.events(groom.KindGroomUndone); !slices.Equal(got, []string{": Groom of FAKE undone: 4 put back, 0 left"}) {
					t.Error(got)
				}
			}},
		{name: "an item that changed later stays", before: func(r *groomRig) {
			r.apply(done+","+groomLine("obsolete", "FAKE-3", ""), "")
			ctx, title := r.t.Context(), "later"
			for range 130 { // each change of the fake takes one second
				r.must(r.f.FakeTracker.Update(ctx, r.items["FAKE-1"], source.ItemPatch{Title: &title}))
			}
			r.must(r.f.FakeTracker.Update(ctx, r.items["FAKE-2"], source.ItemPatch{Title: &title}))
			var last []groom.Last
			r.must(r.run("groom.last", `{"project":"fake"}`, &last))
			if len(last) != 1 || last[0].Project != "FAKE" || !slices.Equal(last[0].Changed, []string{"FAKE-2"}) {
				r.t.Errorf("last: %+v", last)
			}
		}, undone: []string{"FAKE-3"}, left: []string{"FAKE-2"},
			check: func(t *testing.T, r *groomRig) {
				if r.item("FAKE-2").StatusOptionID != "done" || r.item("FAKE-3").StatusOptionID != "todo" {
					t.Error("wrong states")
				}
			}},
		{name: "a failed item does not keep the journal", before: func(r *groomRig) {
			r.apply(done, "")
			r.f.fail["status FAKE-2"] = "before"
		}, failed: []string{"FAKE-2"},
			check: func(t *testing.T, r *groomRig) {
				if _, err := r.undo(); err == nil || err.Error() != "No Groom to undo in FAKE." {
					t.Error(err)
				}
			}},
		{name: "no Groom", err: "No Groom to undo in FAKE."},
		{name: "a stop before a write", before: func(r *groomRig) {
			r.f.fail["comment FAKE-2"] = "before"
			r.f.fail["status FAKE-3"] = "before"
			r.apply(done+","+groomLine("obsolete", "FAKE-3", ""), "")
			clear(r.f.fail)
		}, undone: []string{"FAKE-3"}},
		{name: "a stop after a write", before: func(r *groomRig) {
			r.f.fail["body FAKE-2"] = "after"
			r.f.fail["status FAKE-3"] = "after"
			r.f.fail["triage FAKE-4"] = "after"
			r.apply(groomLine("merge", "FAKE-2 FAKE-6", `,"keep":"FAKE-2","description":"new two"`)+","+
				groomLine("obsolete", "FAKE-3", "")+","+groomLine("done", "FAKE-4", ""), "")
			clear(r.f.fail)
		}, undone: []string{"FAKE-2", "FAKE-3", "FAKE-4"},
			check: func(t *testing.T, r *groomRig) {
				if r.item("FAKE-2").Body != "old two\n\n"+groomBlock || r.item("FAKE-3").StatusOptionID != "todo" || r.pending() != "FAKE-4 FAKE-6" {
					t.Error(r.item("FAKE-2").Body, r.item("FAKE-3").StatusOptionID, r.pending())
				}
			}},
		{name: "the same review adds to the journal", before: func(r *groomRig) {
			r.apply(done, groomReviewArg)
			r.apply(groomLine("obsolete", "FAKE-3", ""), groomReviewArg)
		}, undone: []string{"FAKE-2", "FAKE-3"}},
		{name: "200 items with long descriptions", before: func(r *groomRig) {
			var lines []string
			for range 100 {
				keep := r.create("keep", strings.Repeat("long text ", 2000), "")
				other := r.create("other", "", "")
				lines = append(lines, groomLine("merge", keep.Key+" "+other.Key, `,"keep":"`+keep.Key+`","description":"short"`))
			}
			r.publish()
			if out := r.apply(strings.Join(lines, ","), ""); len(out.Outcome.Written) != 100 || !out.Undoable {
				r.t.Fatal(out.Outcome.Failed)
			}
		}, check: func(t *testing.T, r *groomRig) {
			for key, ref := range r.items {
				if i, err := r.f.Item(t.Context(), ref); err == nil && i.Title == "keep" && len(i.Body) != 20000 {
					t.Fatal(key, len(i.Body))
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newGroomRig(t)
			if tc.before != nil {
				tc.before(r)
				r.publish()
			}
			out, err := r.undo()
			if got := fmt.Sprint(err); tc.err == "" && err != nil || tc.err != "" && got != tc.err {
				t.Fatal(err)
			}
			if tc.name == "200 items with long descriptions" {
				if len(out.Undone) != 200 || len(out.Left)+len(out.Failed) != 0 {
					t.Error(len(out.Undone), out.Left, out.Failed)
				}
			} else if !slices.Equal(out.Undone, tc.undone) && len(out.Undone)+len(tc.undone) > 0 ||
				!slices.Equal(out.Left, tc.left) && len(out.Left)+len(tc.left) > 0 ||
				!slices.Equal(slices.Sorted(maps.Keys(out.Failed)), tc.failed) {
				t.Errorf("%+v", out)
			}
			if tc.check != nil {
				tc.check(t, r)
			}
		})
	}
}

// The journal of a Groom that an old daemon wrote: Undo works after the copy.
func TestGroomMoveState(t *testing.T) {
	r := newGroomRig(t)
	two, status := r.items["FAKE-2"], "done"
	r.must(r.f.FakeTracker.Update(r.t.Context(), two, source.ItemPatch{Status: &status}))
	r.publish()
	project, err := json.Marshal(r.p.Ref)
	r.must(err)
	ref, err := json.Marshal(two)
	r.must(err)
	data := t.TempDir()
	// A stop of the old daemon left a half line.
	old := fmt.Appendf(nil, `{"type":"begin","at":"2026-10-01T10:00:00Z","project":%s,"review":"2026-10-01T09:00:00.25Z"}
{"type":"entry","at":"2026-10-01T10:00:01Z","entry":{"key":"FAKE-2","ref":%s,"status":"todo"}}
{"type":"written","at":"2026-10-01T10:00:02Z","key":"FAKE-2"}
{"type":"entry","entry":{"key":"FA`, project, ref)
	r.must(os.MkdirAll(filepath.Join(data, "groom"), 0o700))
	write := func() {
		r.must(os.WriteFile(filepath.Join(data, "groom", "FAKE.jsonl"), old, 0o600))
		r.must(groom.MoveState(t.Context(), data, r.db))
	}
	// A file that does not read does not stop the start.
	r.must(os.Mkdir(filepath.Join(data, "groom", "ACME.jsonl"), 0o700))
	write()
	// The same review adds to the copied journal.
	r.apply(groomLine("obsolete", "FAKE-3", ""), groomReviewArg)
	r.publish()
	out, err := r.undo()
	r.must(err)
	if !slices.Equal(out.Undone, []string{"FAKE-2", "FAKE-3"}) || r.item("FAKE-2").StatusOptionID != "todo" {
		t.Fatalf("%+v %s", out, r.item("FAKE-2").StatusOptionID)
	}
	// A second start copies nothing: the undone journal does not come back.
	write()
	if _, err := r.undo(); err == nil || err.Error() != "No Groom to undo in FAKE." {
		t.Error(err)
	}
}

// TestGroomLineIsAtomic runs Groom on the ticket store of the daemon: a line that fails changes nothing.
func TestGroomLineIsAtomic(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	b, _, core, _ := builtintest.Open(t, "ABC")
	r := &groomRig{t: t, items: map[string]vendors.ItemRef{}}
	projects, err := b.Projects(ctx)
	r.must(err)
	p := projects[0]
	create := func(title, parent string) vendors.ItemRef {
		ref, err := b.Create(ctx, p.Ref, source.ItemDraft{Title: title, Parent: parent})
		r.must(err)
		return ref
	}
	parent := create("Parent", "")
	sub, open := create("Sub", parent.ID), create("Open", "")
	note, entry, err := b.(source.IntakeCreator).CreateIntake(ctx, p.Ref, source.ItemDraft{Title: "Note"})
	r.must(err)

	m, err := corestore.Open(context.Background(), filepath.Join(dir, "telemetry.db"))
	r.must(err)
	t.Cleanup(func() { m.Close() })
	oplog := fleettest.Records(t, dir, webserver.RecordShapes(), time.Now)
	set, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: noRows{}})
	r.must(err)
	book := poll.NewBook(poll.BookConfig{DB: m})
	board := work.NewBoard(work.Options{Docs: book, Vendors: groomVendors{b}, Settings: set, Store: oplog, Machine: groomDevice, Now: time.Now,
		Rows: session.NewWriter(&groomRows{}, nil, nil, "mbp", "fritz", nil),
		Refresh: func(context.Context, vendors.VendorRefresh) (vendors.VendorRefreshAnswer, error) {
			return vendors.VendorRefreshAnswer{}, nil
		}})
	statuses, err := b.Statuses(ctx, p.Ref)
	r.must(err)
	items, err := b.Items(ctx, p.Ref, time.Time{}, 100)
	r.must(err)
	waiting, err := b.(source.IntakeTriager).Intake(ctx, p.Ref)
	r.must(err)
	r.must(book.PutProject(ctx, source.TrackerRead{Summary: p, StatusOptions: statuses, Items: items, Intake: waiting, FetchedAt: time.Now()}, nil))
	board.Changed()
	g := groom.New(board, groom.NewJournal(core, time.Now),
		ai.NewOutputs(fleet.NewCollection[ai.AIOutput](oplog, "ai-outputs", groomDevice), time.Now))
	r.acts = webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
	r.acts.Add(g.Actions()...)

	var got groomApplied
	args, err := json.Marshal(map[string]any{"project": "ABC", "intake": map[string]any{note.Key: entry}, "lines": []groom.Proposal{
		{Kind: "obsolete", Keys: []string{parent.Key}, Reason: "Not needed."},
		{Kind: "obsolete", Keys: []string{open.Key}, Reason: "Old."},
		{Kind: "fold", Keys: []string{note.Key}, Parent: open.Key},
	}})
	r.must(err)
	r.must(r.run("groom.apply", string(args), &got))
	if len(got.Outcome.Written) != 2 || len(got.Outcome.Failed) != 1 {
		t.Fatalf("outcome: %+v", got.Outcome)
	}
	state := func(ref vendors.ItemRef) string {
		i, err := b.Item(ctx, ref)
		r.must(err)
		comments, err := b.Comments(ctx, ref)
		r.must(err)
		n := slices.IndexFunc(statuses, func(o source.StatusOption) bool { return o.ID == i.StatusOptionID })
		return fmt.Sprintf("%s %d %q", statuses[n].Group, len(comments), i.ParentID)
	}
	check := func(when string, ref vendors.ItemRef, want string) {
		if got := state(ref); got != want {
			t.Errorf("%s: %s is %s, want %s", when, ref.Key, got, want)
		}
	}
	check("apply", parent, `backlog 0 ""`)
	check("apply", sub, `backlog 0 "`+parent.ID+`"`)
	check("apply", open, `cancelled 1 ""`)
	check("apply", note, `backlog 0 "`+open.ID+`"`)

	r.must(r.run("groom.undo", `{"project":"ABC"}`, &groom.Undone{}))
	check("undo", open, `backlog 2 ""`)
	check("undo", note, `backlog 1 ""`)
	if waiting, err := b.(source.IntakeTriager).Intake(ctx, p.Ref); err != nil || len(waiting) != 1 {
		t.Errorf("intake after undo: %v %v", waiting, err)
	}
}

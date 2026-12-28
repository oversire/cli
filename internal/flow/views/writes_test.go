package views_test

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	vendorbook "github.com/oversire/cli/internal/vendors"
)

func (r *rig) refresh(_ context.Context, vr vendorbook.VendorRefresh) (vendorbook.VendorRefreshAnswer, error) {
	r.mu.Lock()
	r.reads = append(r.reads, vr)
	r.mu.Unlock()
	for _, m := range vr.Marks {
		r.note("mark " + m.ID + " " + cmp.Or(m.Status, "-") + " " + cmp.Or(m.Actor, string(m.ActorType)))
	}
	if !vr.Hint {
		r.note("read")
	}
	if r.onRead != nil {
		return vendorbook.VendorRefreshAnswer{}, r.onRead()
	}
	return vendorbook.VendorRefreshAnswer{Done: true, Failed: r.failed}, nil
}

func (r *rig) note(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.log = append(r.log, line)
}

func (r *rig) project() source.Project {
	list, err := r.f.Projects(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	return list[0]
}

// load gives the board a read of the fake tracker that started at at.
func (r *rig) load(at time.Time) {
	r.t.Helper()
	r.loadClosed(at, 100)
}

// loadClosed is load with at most limit closed items.
func (r *rig) loadClosed(at time.Time, limit int) {
	r.t.Helper()
	ctx, p := r.t.Context(), r.project()
	statuses, _ := r.f.Statuses(ctx, p.Ref)
	items, _ := r.f.Items(ctx, p.Ref, time.Time{}, limit)
	index, _ := r.f.Index(ctx, p.Ref)
	intake, _ := r.f.Intake(ctx, p.Ref)
	epics, _ := r.f.Epics(ctx, p.Ref)
	err := r.docs.PutProject(ctx, source.TrackerRead{Summary: p, StatusOptions: statuses, Items: items, Index: index, Intake: intake,
		Epics: epics, FetchedAt: at, Me: vendorbook.PersonRef{ID: "me", Name: "Me"}, HasPriority: true}, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	r.board.Changed()
}

// item gives the item of the tracker.
func (r *rig) item(id string) source.Item {
	i, err := r.f.Item(r.t.Context(), sessionbook.ItemRef{ID: id})
	if err != nil {
		r.t.Fatal(err)
	}
	return i
}

// written gives the rows of the daemon: kind, item, actor and summary.
func (r *rig) written() []string {
	r.writer.Flush(r.t.Context())
	out := []string{}
	for _, d := range r.rows.got {
		out = append(out, fmt.Sprintf("%s %s %s: %s", d.Kind, d.Item, d.Actor, d.Summary))
	}
	if err := adaptertest.EventRows(r.rows.got); err != nil {
		r.t.Error(err)
	}
	return out
}

// run is call for an agent, or for a person at a CLI.
func (r *rig) run(ctx context.Context, id, args, agent string) (app.AppCallResult, error) {
	return r.book.Command(ctx, event.Actor{Type: event.ActorHuman, Via: "cli", Machine: "mbp"}, id, app.ActionRequest{Args: json.RawMessage(args), Agent: agent})
}

// flaky is a tracker whose writes of one item fail.
type flaky struct {
	*adaptertest.FakeTracker
	id string
}

func (f flaky) Update(ctx context.Context, i sessionbook.ItemRef, p source.ItemPatch) error {
	if i.ID == f.id {
		return errors.New("timeout")
	}
	return f.FakeTracker.Update(ctx, i, p)
}

// plain is a tracker with no capability and no capability flag.
type plain struct{ bare }

func (plain) Flags() []vendorbook.Capability { return nil }

// elsewhere finds each key in another account.
type elsewhere struct{ *adaptertest.FakeTracker }

func (elsewhere) ItemByKey(context.Context, string) (sessionbook.ItemRef, error) {
	return sessionbook.ItemRef{Project: sessionbook.ProjectRef{Account: vendorbook.AccountID{Provider: "plane", ID: "other"}}, ID: "x", Key: "ZED-1"}, nil
}

func TestItemWrites(t *testing.T) {
	ctx := context.Background()
	const (
		no    = app.AppCallNotAllowed
		agent = "claude s1"
		user  = "fritz@example.com"
	)
	asBare := func(f *adaptertest.FakeTracker) vendorbook.Adapter { return plain{bare{f}} }
	// deep adds FAKE-9 below FAKE-3.
	deep := func(r *rig) {
		if _, err := r.f.Create(ctx, r.project().Ref, source.ItemDraft{Title: "Deeper", Parent: "i3"}); err != nil {
			t.Fatal(err)
		}
		r.load(now)
	}
	// labelled gives FAKE-3 the label bug by its id, and adds the label ui.
	labelled := func(r *rig) {
		labels, _ := r.f.Labels(ctx, r.project().Ref)
		_, _ = r.f.CreateLabel(ctx, r.project().Ref, "ui", "#00ff00")
		_ = r.f.Update(ctx, sessionbook.ItemRef{ID: "i3"}, source.ItemPatch{Labels: []string{labels[0].ID}})
	}
	big := base64.StdEncoding.EncodeToString(make([]byte, 10<<20+1))
	runWrites(t, []writeCase{
		{name: "status", calls: []actionCall{{id: "item.setStatus", args: `{"key":"fake-3","status":"done"}`, summary: "FAKE-3 is Done."}},
			rows: []string{"item.state_changed FAKE-3 " + user + ": In Progress → Done"}, log: []string{"mark i3 done human", "read"},
			check: func(t *testing.T, r *rig) {
				if _, data := r.call("item.get", `{"key":"FAKE-3"}`); !holds(map[string]any{"status": "Done"}, data) {
					t.Errorf("item show does not have the write: %v", data)
				}
			}},
		{name: "unknown status", calls: []actionCall{{id: "item.setStatus", args: `{"key":"FAKE-3","status":"Nope"}`, status: no,
			summary: "FAKE has no status Nope. It has: Todo, In Progress, Done."}}, rows: []string{}, log: []string{}},
		{name: "parent with an open sub-item", calls: []actionCall{{id: "item.setStatus", args: `{"key":"FAKE-2","status":"Done"}`, status: no,
			summary: "FAKE-2 has 1 open sub-item. Close it first. Set subItems to true (CLI: --sub-items), or set force to true."},
			{id: "item.update", args: `{"key":"FAKE-2","patch":{"status":"done"}}`, status: no, summary: "FAKE-2 has 1 open sub-item. Close it first."},
		}, rows: []string{}, log: []string{}},
		{name: "force", calls: []actionCall{{id: "item.setStatus", args: `{"key":"FAKE-2","status":"Done","force":true}`, summary: "FAKE-2 is Done."}},
			check: func(t *testing.T, r *rig) {
				if r.item("i2").StatusOptionID != "done" || r.item("i3").StatusOptionID != "doing" {
					t.Error("force writes the parent only")
				}
			}},
		{name: "sub-items at two levels", setup: deep,
			calls: []actionCall{{id: "item.setStatus", args: `{"key":"FAKE-2","status":"done","subItems":true}`, agent: agent, summary: "FAKE-2 is Done."}},
			rows:  []string{"item.state_changed FAKE-2 " + agent + ": Todo → Done"},
			log:   []string{"mark i2 done " + agent, "mark i3 - " + agent, "mark i10 - " + agent, "read"}},
		{name: "one sub-item fails", wrap: func(f *adaptertest.FakeTracker) vendorbook.Adapter { return flaky{f, "i3"} }, setup: deep,
			calls: []actionCall{{id: "item.setStatus", args: `{"key":"FAKE-2","status":"done","subItems":true}`, status: app.AppCallFailed,
				summary: "Could not set 1 of 3 items to Done"}},
			rows: []string{"item.state_changed FAKE-2 " + user + ": Todo → Done"}, log: []string{"mark i2 done human", "mark i10 - human", "read"}},
		{name: "the parent closes after the last sub-item with no read between", calls: []actionCall{
			{id: "item.setStatus", args: `{"key":"FAKE-3","status":"done"}`, summary: "FAKE-3 is Done."},
			{id: "item.setStatus", args: `{"key":"FAKE-2","status":"done"}`, summary: "FAKE-2 is Done."}}},
		{name: "a refresh that fails", setup: func(r *rig) { r.onRead = func() error { return errors.New("no poll") } },
			calls: []actionCall{{id: "item.setStatus", args: `{"key":"FAKE-3","status":"done"}`, summary: "FAKE-3 is Done."}}},
		{name: "priority", calls: []actionCall{{id: "item.setPriority", args: `{"key":"FAKE-3","priority":"low"}`, summary: "FAKE-3 has priority Low."},
			{id: "item.setPriority", args: `{"key":"FAKE-3","priority":"soon"}`, status: no,
				summary: "FAKE has no priority soon. It has: Urgent, High, Medium, Low, None."}},
			rows: []string{}, log: []string{"mark i3 - human", "read"},
			check: func(t *testing.T, r *rig) {
				if _, data := r.call("item.get", `{"key":"FAKE-3"}`); !holds(map[string]any{"priority": "Low"}, data) {
					t.Errorf("item: %v", data)
				}
			}},
		{name: "no capability", wrap: asBare, calls: []actionCall{
			{id: "item.setPriority", args: `{"key":"FAKE-3","priority":"low"}`, status: no, summary: "Fake has no priority."},
			{id: "item.setLabels", args: `{"key":"FAKE-3","labels":[]}`, status: no, summary: "Fake has no labels."},
			{id: "item.update", args: `{"key":"FAKE-3","parent":"none"}`, status: no, summary: "Fake has no sub-items."},
			{id: "item.edit", args: `{"key":"FAKE-3","dueDate":"2026-10-02"}`, status: no, summary: "Fake has no dates."},
			{id: "item.edit", args: `{"key":"FAKE-3","estimate":"M"}`, status: no, summary: "Fake has no estimates."},
			{id: "item.relate", args: `{"key":"FAKE-3","kind":"blocks","other":"FAKE-2"}`, status: no, summary: "Fake has no relations."},
			{id: "item.link", args: `{"key":"FAKE-3","url":"https://x.test"}`, status: no, summary: "Fake has no links."},
			{id: "item.attach", args: `{"key":"FAKE-3","name":"a","data":""}`, status: no, summary: "Fake has no attachments."},
			{id: "item.assignMe", args: `{"key":"FAKE-3"}`, status: no, summary: "Fake has no assign to me."},
		}, rows: []string{}},
		{name: "labels", setup: labelled, calls: []actionCall{
			{id: "item.setLabels", args: `{"key":"FAKE-3","add":["UI"]}`, summary: "FAKE-3 labels: bug, ui."},
			{id: "item.setLabels", args: `{"key":"FAKE-3","remove":["bug"]}`, summary: "FAKE-3 labels: ui."},
			{id: "item.setLabels", args: `{"key":"FAKE-3","labels":[]}`, summary: "FAKE-3 has no labels."},
			{id: "item.setLabels", args: `{"key":"FAKE-3","labels":["x"]}`, status: no, summary: "No label x. Use: bug, ui."},
			{id: "item.setLabels", args: `{"key":"FAKE-3"}`, status: no, summary: "Give labels, or add and remove."},
			{id: "item.setLabels", args: `{"key":"FAKE-3","labels":[],"add":["ui"]}`, status: no, summary: "Give labels, or add and remove, not both."},
		}, rows: []string{}},
		{name: "a label that the project does not list", calls: []actionCall{{id: "item.setLabels", args: `{"key":"FAKE-3","add":["bug"]}`, status: no,
			summary: "FAKE-3 has the label bug, which FAKE does not list. Give labels to set all."}}},
		{name: "update", calls: []actionCall{
			{id: "item.update", args: `{"key":"FAKE-3","title":"New","parent":"none","dueDate":"2026-10-02",
				"relations":[{"kind":"blocks","item":{"project":{"account":{"provider":"fake-tracker","id":"fake"},"id":"p1","key":"FAKE"},"id":"i2","key":"FAKE-2","url":"u"}}]}`,
				summary: "FAKE-3 is updated."},
			{id: "item.update", args: `{"key":"FAKE-3"}`, status: no, summary: "Give a title, a parent, a start, a due day, an estimate, a patch or relations."},
			{id: "item.update", args: `{"key":"FAKE-3","parent":"FAKE-99"}`, status: no, summary: "OverSire has no loaded item FAKE-99."},
			{id: "item.update", args: `{"key":"FAKE-3","startDate":"2026-02-30"}`, status: no, summary: "startDate must be a date as YYYY-MM-DD."},
		}, rows: []string{}, check: func(t *testing.T, r *rig) {
			i := r.item("i3")
			rel, _ := r.f.Relations(ctx, sessionbook.ItemRef{ID: "i3"})
			if i.Title != "New" || i.ParentID != "" || i.Fields[source.FieldDue] != "2026-10-02" || len(rel) != 1 {
				t.Errorf("item: %+v %v", i, rel)
			}
		}},
		{name: "edit", calls: []actionCall{
			{id: "item.edit", args: `{"key":"FAKE-3","title":"New","body":"Shut."}`, agent: agent, summary: "FAKE-3 is edited."},
			{id: "item.edit", args: `{"key":"FAKE-3","title":"New","body":"Shut."}`, summary: "FAKE-3 is edited."},
			{id: "item.edit", args: `{"key":"FAKE-3","title":""}`, status: no, summary: "Give a title, a body, a start, a due day or an estimate."},
		}, rows: []string{"item.updated FAKE-3 " + agent + ": Title, Description (−22 characters)"}},
		{name: "comment", calls: []actionCall{{id: "item.comment", args: `{"key":"FAKE-3","body":"Done."}`, agent: agent, summary: "Comment added to FAKE-3."},
			{id: "item.comment", args: `{"key":"FAKE-3","body":""}`, status: no, summary: "The comment is empty."}},
			rows: []string{}, log: []string{"mark i3 - " + agent, "read"}},
		{name: "assign", calls: []actionCall{
			{id: "item.assignMe", args: `{"key":"FAKE-2"}`, summary: "FAKE-2 is assigned to you."},
			{id: "item.assign", args: `{"key":"FAKE-3","people":[]}`, summary: "FAKE-3 has no assignee."},
			{id: "item.assign", args: `{"key":"FAKE-1","people":["ME","me"]}`, summary: "FAKE-1 is assigned."},
			{id: "item.assign", args: `{"key":"FAKE-1","people":["bob"]}`, status: no, summary: "No person bob in FAKE. Use: Me."},
		}, rows: []string{}, check: func(t *testing.T, r *rig) {
			if got := []int{len(r.item("i2").Assignees), len(r.item("i3").Assignees), len(r.item("i1").Assignees)}; !slices.Equal(got, []int{1, 0, 1}) {
				t.Errorf("assignees: %v", got)
			}
		}},
		{name: "start two times", calls: []actionCall{
			{id: "item.start", args: `{"key":"FAKE-2"}`, summary: "FAKE-2 is in progress."},
			{id: "item.start", args: `{"key":"FAKE-2"}`, summary: "FAKE-2 is in progress."},
		}, rows: []string{"item.state_changed FAKE-2 " + user + ": Todo → In Progress"}, check: func(t *testing.T, r *rig) {
			if i := r.item("i2"); i.StatusOptionID != "doing" || !slices.Equal(i.Assignees, []string{"me"}) {
				t.Errorf("item: %+v", i)
			}
		}},
		{name: "reopen", calls: []actionCall{{id: "item.reopen", args: `{"key":"FAKE-1"}`, summary: "FAKE-1 is open again."}},
			rows: []string{"item.state_changed FAKE-1 " + user + ": Done → In Progress"}},
		{name: "close sub-items", calls: []actionCall{
			{id: "item.closeSubItems", args: `{"key":"FAKE-2"}`, agent: agent, status: no, summary: "An agent cannot run item.closeSubItems. Ask the user to run it."},
			{id: "item.closeSubItems", args: `{"key":"FAKE-2","keys":["fake-3"]}`, summary: "1 sub-item of FAKE-2 closed."},
			{id: "item.closeSubItems", args: `{"key":"FAKE-2"}`, status: no, summary: "FAKE-2 has no open sub-items to close."},
		}, rows: []string{}, log: []string{"mark i3 - human", "read"}, check: func(t *testing.T, r *rig) {
			list, _ := r.f.Comments(ctx, sessionbook.ItemRef{ID: "i3"})
			if r.item("i3").StatusOptionID != "done" || list[len(list)-1].Body != "OverSire closed this sub-item with its parent FAKE-2." {
				t.Errorf("sub-item: %+v", list)
			}
		}},
		{name: "relate", calls: []actionCall{
			{id: "item.relate", args: `{"key":"FAKE-2","kind":"BLOCKEDBY","other":"fake-3"}`, summary: "FAKE-2 blockedBy FAKE-3."},
			{id: "item.relate", args: `{"key":"FAKE-2","kind":"blockedBy","other":"FAKE-3","remove":true}`, summary: "FAKE-2 blockedBy FAKE-3."},
			{id: "item.relate", args: `{"key":"FAKE-2","kind":"after","other":"FAKE-3"}`, status: no,
				summary: "No relation kind after. Use: blockedBy, blocks, relatesTo, duplicate."},
			{id: "item.relate", args: `{"key":"FAKE-2","kind":"blocks","other":"FAKE-99"}`, status: no, summary: "Fake has no item FAKE-99."},
		}, rows: []string{}, check: func(t *testing.T, r *rig) {
			if rel, _ := r.f.Relations(ctx, sessionbook.ItemRef{ID: "i2"}); len(rel) != 0 {
				t.Errorf("relations: %v", rel)
			}
		}},
		{name: "relate over two accounts", wrap: func(f *adaptertest.FakeTracker) vendorbook.Adapter { return elsewhere{f} },
			calls: []actionCall{{id: "item.relate", args: `{"key":"FAKE-2","kind":"blocks","other":"ZED-1"}`, status: no,
				summary: "Relations work only inside one tracker workspace. FAKE-2 is in fake-tracker:fake, ZED-1 is in plane:other."}}},
		{name: "link", calls: []actionCall{
			{id: "item.link", args: `{"key":"FAKE-3","url":"https://x.test/a"}`, summary: "Link added to FAKE-3."},
			{id: "item.link", args: `{"key":"FAKE-3","url":"ftp://x.test"}`, status: no, summary: "Give an http or https URL."},
		}, rows: []string{"item.link_added FAKE-3 " + user + ": https://x.test/a"}},
		{name: "attach", calls: []actionCall{
			{id: "item.attach", args: `{"key":"FAKE-3","name":"a.txt","data":"aGk="}`, summary: "a.txt is attached to FAKE-3."},
			{id: "item.attach", args: `{"key":"FAKE-40","name":"b.txt","data":"aGk=","project":"FAKE","id":"w40"}`, summary: "b.txt is attached to FAKE-40."},
			{id: "item.attach", args: `{"key":"FAKE-40","name":"b.txt","data":"aGk="}`, status: no, summary: "OverSire has no loaded item FAKE-40."},
			{id: "item.attach", args: `{"key":"FAKE-3","data":"aGk="}`, status: no, summary: "Give the file name."},
			{id: "item.attach", args: `{"key":"FAKE-3","name":"a","data":"%%"}`, status: no, summary: "The data is not base64."},
			{id: "item.attach", args: `{"key":"FAKE-3","name":"a","data":"` + big + `"}`, status: no, summary: "The file has 11 MB. The limit is 10 MB."},
		}, rows: []string{"item.attachment_added FAKE-3 " + user + ": a.txt", "item.attachment_added FAKE-40 " + user + ": b.txt"}, log: []string{}},
		{name: "areas", calls: []actionCall{
			{id: "item.setAreas", args: `{"key":"FAKE-3","areas":["Status Page","api","api","no/pe"]}`, summary: "FAKE-3 areas: status-page, api."},
			{id: "item.setAreas", args: `{"key":"FAKE-3","areas":[]}`, summary: "FAKE-3 has no areas."},
		}, rows: []string{"item.areas_set FAKE-3 " + user + ": status-page, api", "item.areas_set FAKE-3 " + user + ": No areas"},
			check: func(t *testing.T, r *rig) {
				rec, ok, err := r.store.Record("item-areas", "fake/p1/i3")
				if !ok || err != nil || !strings.Contains(string(rec), `"areas":[],"source":"user","updatedAt":"2026-10-01T12:00:02Z"`) {
					t.Errorf("record: %s %v", rec, err)
				}
			}},
		{name: "favorite", calls: []actionCall{
			{id: "item.favorite", args: `{"key":"FAKE-3"}`, agent: agent, summary: "FAKE-3 is in Favorites."},
			{id: "item.favorite", args: `{"key":"FAKE-3","on":true}`, summary: "FAKE-3 is in Favorites."},
			{id: "item.favorite", args: `{"key":"FAKE-3","on":false}`, summary: "FAKE-3 is not in Favorites."},
		}, rows: []string{"item.favorited FAKE-3 " + user + ": Added to Favorites", "item.unfavorited FAKE-3 " + user + ": Removed from Favorites"},
			log: []string{}, check: func(t *testing.T, r *rig) {
				if _, ok, _ := r.store.Record("pins", "item:FAKE-3"); ok {
					t.Error("the pin stays")
				}
			}},
		{name: "mark as read", calls: []actionCall{
			{id: "item.markRead", args: `{"key":"FAKE-3"}`, agent: agent, status: no, summary: "An agent cannot run item.markRead. Ask the user to run it."},
			{id: "item.markRead", args: `{"key":"FAKE-3"}`, summary: "FAKE-3 is read."},
		}, rows: []string{}, check: func(t *testing.T, r *rig) {
			m, ok, err := fleet.NewCollection[work.ReadMark](r.store, work.CollectionReadMarks, device).Get("FAKE-3")
			if !ok || err != nil || m.ReadAt == nil {
				t.Errorf("mark: %+v %v", m, err)
			}
		}},
	})
}

type actionCall struct {
	id, args, agent string
	status          app.AppCallStatus // empty: ok
	summary         string
}

// writeCase is one row of a table of writes: the calls, then the rows, the marks and reads, and a check.
type writeCase struct {
	name  string
	wrap  func(*adaptertest.FakeTracker) vendorbook.Adapter
	setup func(*rig)
	calls []actionCall
	rows  []string // nil: not checked
	log   []string // nil: not checked
	check func(t *testing.T, r *rig)
}

func runWrites(t *testing.T, cases []writeCase) {
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, tc.wrap)
			if tc.setup != nil {
				tc.setup(r)
			}
			for _, c := range tc.calls {
				r.at = r.at.Add(time.Second) // the id of a row has the time
				res, err := r.run(t.Context(), c.id, c.args, c.agent)
				if err != nil || res.Status != cmpStatus(c.status) || res.Summary != c.summary {
					t.Errorf("%s: %s %q %v\nwant %q", c.id, res.Status, res.Summary, err, c.summary)
				}
			}
			if got := r.written(); tc.rows != nil && !slices.Equal(got, tc.rows) {
				t.Errorf("rows: %q\nwant %q", got, tc.rows)
			}
			if tc.log != nil && !slices.Equal(r.log, tc.log) {
				t.Errorf("marks and reads: %q\nwant %q", r.log, tc.log)
			}
			if tc.check != nil {
				tc.check(t, r)
			}
		})
	}
}

// held is a tracker whose comments wait for release, and fail when fail is set.
type held struct {
	*adaptertest.FakeTracker
	calls   chan struct{}
	release chan struct{}
	fail    *bool
}

func (h held) Comment(ctx context.Context, i sessionbook.ItemRef, markdown string) error {
	h.calls <- struct{}{}
	<-h.release
	if *h.fail {
		*h.fail = false
		return errors.New("timeout")
	}
	return h.FakeTracker.Comment(ctx, i, markdown)
}

func TestFinish(t *testing.T) {
	const args, ok = `{"key":"FAKE-3","body":"Done."}`, "Comment added to FAKE-3."
	for _, tc := range []struct {
		name string
		// steps: "leave" is a call whose caller leaves during the write, "call" and "agent" are calls that end,
		// "pair" is two calls at the same time.
		steps []string
		fail  bool
		want  []string // the summary of each answer
		wrote int      // the calls of the vendor
	}{
		{name: "a repeat after the caller left gets the answer one time", steps: []string{"leave", "call", "call"}, want: []string{ok, ok}, wrote: 2},
		{name: "two equal calls write two times", steps: []string{"call", "call"}, want: []string{ok, ok}, wrote: 2},
		{name: "two calls at the same time write one time", steps: []string{"pair"}, want: []string{ok, ok}, wrote: 1},
		{name: "a failed write keeps nothing", steps: []string{"call", "call"}, fail: true, want: []string{"timeout", ok}, wrote: 2},
		{name: "two callers", steps: []string{"leave", "agent"}, want: []string{ok}, wrote: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := held{calls: make(chan struct{}, 9), release: make(chan struct{}), fail: &tc.fail}
			r := newRig(t, func(f *adaptertest.FakeTracker) vendorbook.Adapter { h.FakeTracker = f; return h })
			var got []string
			answer := func(agent string) chan string {
				out := make(chan string, 1)
				go func() {
					res, err := r.run(t.Context(), "item.comment", args, agent)
					out <- cmp.Or(res.Summary, fmt.Sprint(err))
				}()
				return out
			}
			open := false
			release := func() {
				if !open {
					open = true
					close(h.release)
				}
			}
			for _, step := range tc.steps {
				switch step {
				case "leave":
					ctx, leave := context.WithCancel(t.Context())
					done := make(chan error, 1)
					go func() {
						_, err := r.run(ctx, "item.comment", args, "")
						done <- err
					}()
					<-h.calls
					leave()
					if err := <-done; !errors.Is(err, context.Canceled) {
						t.Fatalf("the caller that left: %v", err)
					}
					// The next call gets the answer: it joins the write, or the write kept it.
					release()
				case "pair":
					first := answer("")
					<-h.calls
					joined := make(chan struct{})
					r.onNow = func() { r.onNow = nil; close(joined) }
					second := answer("")
					<-joined
					release()
					got = append(got, <-first, <-second)
				default:
					agent := ""
					if step == "agent" {
						agent = "claude s1"
					}
					release()
					got = append(got, <-answer(agent))
				}
			}
			// The writes of a caller that left end before the rig closes.
			list, _ := r.f.Comments(t.Context(), sessionbook.ItemRef{ID: "i3"})
			if !slices.Equal(got, tc.want) {
				t.Errorf("answers: %q", got)
			}
			if wrote := len(h.calls) + strings.Count(strings.Join(tc.steps, " "), "leave") + strings.Count(strings.Join(tc.steps, " "), "pair"); wrote != tc.wrote {
				t.Errorf("vendor calls: %d, comments %d", wrote, len(list))
			}
		})
	}

	t.Run("the row of a write is there when the caller left", func(t *testing.T) {
		ctx, leave := context.WithCancel(t.Context())
		r := newRig(t, nil)
		read := make(chan struct{})
		var once sync.Once
		r.onRead = func() error { once.Do(func() { leave(); close(read) }); return nil }
		if _, err := r.run(ctx, "item.setStatus", `{"key":"FAKE-3","status":"done"}`, ""); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		<-read
		// The write goes on after the caller left. The first read can come before the row.
		for end := time.Now().Add(30 * time.Second); len(r.written()) == 0 && time.Now().Before(end); {
			runtime.Gosched()
		}
		if got := r.written(); len(got) != 1 {
			t.Errorf("rows: %q", got)
		}
	})
}

func TestShow(t *testing.T) {
	made := source.Item{ID: "i50", Key: "FAKE-50", Title: "Made", StatusOptionID: "todo", Fields: map[string]string{}}
	epic := source.Epic{ID: "e50", Title: "Made epic"}
	get := func(r *rig) string {
		res, _ := r.call("item.get", `{"key":"FAKE-50"}`)
		return res.Summary
	}
	r := newRig(t, nil)
	p := r.project().Ref
	for _, step := range []struct {
		name string
		do   func()
		read func() string
		want string
	}{
		{"a made item shows", func() { r.board.ShowItem(p, made) }, func() string { return get(r) }, "FAKE-50: Made"},
		{"a read that does not have it keeps it", func() { r.load(now.Add(time.Minute)) }, func() string { return get(r) }, "FAKE-50: Made"},
		{"a write shows on it", func() {
			r.at = now.Add(2 * time.Minute)
			r.board.Show(p, "i50", func(i *source.Item) { i.Title = "New" })
		},
			func() string { return get(r) }, "FAKE-50: New"},
		{"a read 5 minutes later drops it", func() { r.load(now.Add(6 * time.Minute)) }, func() string { return get(r) },
			"OverSire has no loaded item FAKE-50."},
		{"a write shows before its read", func() {
			r.at = now.Add(10 * time.Minute)
			r.board.Show(p, "i3", func(i *source.Item) { i.Title = "Shown" })
			r.load(now.Add(9 * time.Minute))
		}, func() string { i, _ := r.board.Item("FAKE-3"); return i.Item.Title }, "Shown"},
		{"a later read wins", func() { r.load(now.Add(11 * time.Minute)) },
			func() string { i, _ := r.board.Item("FAKE-3"); return i.Item.Title }, "Fix the door"},
		{"a hidden intake item", func() {
			r.at = now.Add(20 * time.Minute)
			r.board.HideIntake(p, "in6")
		}, func() string {
			s, _ := r.board.Project("FAKE")
			return fmt.Sprint(len(s.Intake))
		}, "0"},
		{"a later read has it again", func() { r.load(now.Add(21 * time.Minute)) }, func() string {
			s, _ := r.board.Project("FAKE")
			return fmt.Sprint(len(s.Intake))
		}, "1"},
		{"a made epic shows", func() { r.board.ShowEpic(p, epic) }, func() string {
			hit, err := r.board.Epic("Made epic", "FAKE")
			return fmt.Sprint(hit.Epic.ID, err)
		}, "e50<nil>"},
	} {
		step.do()
		if got := step.read(); got != step.want {
			t.Errorf("%s: %q, want %q", step.name, got, step.want)
		}
	}
}

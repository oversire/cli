package views_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	vendorbook "github.com/oversire/cli/internal/vendors"
)

// noEpic is a tracker that cannot put an item in an epic.
type noEpic struct{ *adaptertest.FakeTracker }

func (noEpic) SetEpic(context.Context, sessionbook.ItemRef, string) error {
	return errors.New("timeout")
}

// slow is a tracker whose creates wait for release.
type slow struct {
	*adaptertest.FakeTracker
	calls, release chan struct{}
}

func (s slow) Create(ctx context.Context, p sessionbook.ProjectRef, d source.ItemDraft) (sessionbook.ItemRef, error) {
	s.calls <- struct{}{}
	<-s.release
	return s.FakeTracker.Create(ctx, p, d)
}

// ready adds the epic Big work, and gives the project a workspace root when root is set.
func ready(r *rig, root string) {
	r.t.Helper()
	if _, err := r.f.CreateEpic(r.t.Context(), r.project().Ref, source.EpicDraft{Title: "Big work"}); err != nil {
		r.t.Fatal(err)
	}
	err := r.settings.EditProject(r.t.Context(), event.Actor{Type: event.ActorHuman}, "FAKE", func(project, _ map[string]any) ([]string, error) {
		project["orcaRoot"] = root
		return []string{"orcaRoot"}, nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.load(now)
}

func TestCreate(t *testing.T) {
	const (
		no      = app.AppCallNotAllowed
		user    = "fritz@example.com"
		newArgs = `{"project":"FAKE","title":"New"}`
	)
	type call struct {
		id, args string
		status   app.AppCallStatus // empty: ok
		summary  string
		data     map[string]any
	}
	refused := func(args, summary string) call {
		return call{id: "item.create", args: `{"project":"FAKE","title":"New",` + args + `}`, status: no, summary: summary}
	}
	for _, tc := range []struct {
		name  string
		wrap  func(*adaptertest.FakeTracker) vendorbook.Adapter
		root  string // empty: none
		late  bool   // each read fails
		calls []call
		made  int      // the new items of the tracker
		rows  []string // nil: not checked
		check func(t *testing.T, r *rig)
	}{
		{name: "all fields", root: "/w", calls: []call{
			{id: "item.create", args: `{"project":"fake","title":"New","body":" Text.\n","status":"progress","priority":"high","parent":"fake-2",
				"epic":"Big work","labels":["bug","BUG"],"startDate":"2026-10-02","dueDate":"2026-10-03","estimate":"M","branch":"b"}`,
				summary: "FAKE-11 is made under FAKE-2 in Big work.",
				data:    map[string]any{"key": "FAKE-11", "worktree": map[string]any{"group": ".wt/fake-11", "branch": "b", "mode": "own", "root": "/w"}}},
			{id: "item.get", args: `{"key":"FAKE-11"}`, summary: "FAKE-11: New",
				data: map[string]any{"status": "In Progress", "priority": "High"}},
		}, made: 1, rows: []string{"item.worktree.bound FAKE-11 " + user + ": .wt/fake-11 on mbp"},
			check: func(t *testing.T, r *rig) {
				i := r.item("i11")
				if i.Body != "Text." || i.ParentID != "i2" || i.EpicID == "" || len(i.Labels) != 1 || i.Fields[source.FieldDue] != "2026-10-03" {
					t.Errorf("item: %+v", i)
				}
			}},
		{name: "refusals", root: "/w", calls: []call{
			{id: "item.create", args: `{"project":"NOPE","title":"New"}`, status: no, summary: "OverSire has no loaded project NOPE."},
			refused(`"status":"Nope"`, "No status Nope. Use: Todo, In Progress, Done."),
			refused(`"priority":"soon"`, "No priority soon. Use: Urgent, High, Medium, Low, None."),
			refused(`"parent":"FAKE-99"`, "OverSire has no loaded item FAKE-99."),
			refused(`"labels":["x"]`, "No label x. Use: bug."),
			refused(`"dueDate":"soon"`, "dueDate must be a date as YYYY-MM-DD."),
		}, rows: []string{}},
		{name: "no capability", root: "/w", wrap: func(f *adaptertest.FakeTracker) vendorbook.Adapter { return plain{bare{f}} }, calls: []call{
			refused(`"priority":"low"`, "Fake has no priority."),
			refused(`"parent":"FAKE-2"`, "Fake has no sub-items."),
			refused(`"epic":"Big work"`, "FAKE has no epics."),
			refused(`"labels":["bug"]`, "Fake has no labels."),
			refused(`"estimate":"M"`, "Fake has no estimates."),
		}, rows: []string{}},
		{name: "the epic fails", root: "/w", wrap: func(f *adaptertest.FakeTracker) vendorbook.Adapter { return noEpic{f} },
			calls: []call{{id: "item.create", args: `{"project":"FAKE","title":"New","epic":"Big work"}`,
				summary: "FAKE-11 is made. It is not in Big work: timeout."}}, made: 1},
		{name: "the binding fails", calls: []call{{id: "item.create", args: newArgs,
			summary: "FAKE-11 is made. No worktree binding: the project FAKE has no workspace root. Set it in Settings › Projects."}}, made: 1},
		{name: "the read fails", root: "/w", late: true, calls: []call{
			{id: "item.create", args: newArgs, summary: "FAKE-11 is made."},
			{id: "item.setStatus", args: `{"key":"FAKE-11","status":"done"}`, summary: "FAKE-11 is Done."},
			{id: "item.create", args: `{"project":"FAKE","title":"Sub","parent":"FAKE-11","shareParentGroup":true}`,
				summary: "FAKE-12 is made under FAKE-11.", data: map[string]any{"worktree": map[string]any{"group": ".wt/fake-11", "mode": "parent"}}},
		}, made: 2},
		{name: "bind a folder", root: "/w", calls: []call{
			{id: "item.bindWorktree", args: `{"key":"fake-3","worktree":"trees/{KEY}","machine":"mini"}`, summary: "FAKE-3 works in trees/FAKE-3 on mini.",
				data: map[string]any{"key": "FAKE-3", "worktree": map[string]any{"parent": "FAKE-2", "branch": "fake-3/fix-the-door"}}},
			{id: "item.bindWorktree", args: `{"key":"FAKE-3","shareParentGroup":true}`, summary: "FAKE-3 works in .wt/fake-2 on mbp."},
			{id: "item.bindWorktree", args: `{"key":"FAKE-3","worktree":".."}`, status: no,
				summary: "No worktree binding for FAKE-3: the path .. is empty or has a .. part."},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, tc.wrap)
			ready(r, tc.root)
			if tc.late {
				r.onRead = func() error { return errors.New("no poll") }
			}
			before, _ := r.f.Items(t.Context(), r.project().Ref, now.AddDate(-1, 0, 0), 100)
			for _, c := range tc.calls {
				r.at = r.at.Add(1e9) // the id of a row has the time
				res, data := r.call(c.id, c.args)
				if res.Status != cmpStatus(c.status) || res.Summary != c.summary || c.data != nil && !holds(c.data, data) {
					t.Errorf("%s: %s %q %v\nwant %q", c.id, res.Status, res.Summary, data, c.summary)
				}
			}
			after, _ := r.f.Items(t.Context(), r.project().Ref, now.AddDate(-1, 0, 0), 100)
			if made := len(after) - len(before); made != tc.made {
				t.Errorf("made %d items, want %d", made, tc.made)
			}
			if got := r.written(); tc.rows != nil && !slices.Equal(got, tc.rows) {
				t.Errorf("rows: %q\nwant %q", got, tc.rows)
			}
			if tc.check != nil {
				tc.check(t, r)
			}
		})
	}

	t.Run("a repeat after the caller left", func(t *testing.T) {
		s := slow{calls: make(chan struct{}, 9), release: make(chan struct{})}
		r := newRig(t, func(f *adaptertest.FakeTracker) vendorbook.Adapter { s.FakeTracker = f; return s })
		ready(r, "/w")
		ctx, leave := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := r.run(ctx, "item.create", newArgs, "")
			done <- err
		}()
		<-s.calls
		leave()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("the caller that left: %v", err)
		}
		close(s.release)
		// The repeat gets the item of the first call. The next equal call makes a second item.
		for _, want := range []string{"FAKE-11 is made.", "FAKE-12 is made."} {
			if res, err := r.run(t.Context(), "item.create", newArgs, ""); err != nil || res.Summary != want {
				t.Errorf("answer: %q %v, want %q", res.Summary, err, want)
			}
		}
		if more := len(s.calls); more != 1 {
			t.Errorf("creates after the first: %d", more)
		}
	})
}

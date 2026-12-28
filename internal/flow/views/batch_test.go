package views_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/internal/tracker/source"
)

// stepped is a linked tracker whose create a test controls.
type stepped struct {
	*adaptertest.FakeTracker
	create func(title string) error // nil: no control
	asked  []string                 // the reads of one item
}

func (s *stepped) Item(ctx context.Context, i sessionbook.ItemRef) (source.Item, error) {
	s.asked = append(s.asked, "item "+i.ID)
	return s.FakeTracker.Item(ctx, i)
}

func (s *stepped) ItemByKey(ctx context.Context, key string) (sessionbook.ItemRef, error) {
	s.asked = append(s.asked, "key "+key)
	return s.FakeTracker.ItemByKey(ctx, key)
}

func (s *stepped) Create(ctx context.Context, p sessionbook.ProjectRef, d source.ItemDraft) (sessionbook.ItemRef, error) {
	if s.create != nil {
		if err := s.create(d.Title); err != nil {
			return sessionbook.ItemRef{}, err
		}
	}
	return s.FakeTracker.Create(ctx, p, d)
}

// receipts is the receipts of a store that can stop to save.
type receipts struct {
	*tracker.Store
	down atomic.Bool
}

func (r *receipts) SaveReceipt(ctx context.Context, rc tracker.Receipt) error {
	if r.down.Load() {
		return errors.New("the daemon stops")
	}
	return r.Store.SaveReceipt(ctx, rc)
}

type batchReply struct {
	ID                     string
	Atomic, More, Replayed bool
	Applied                int
	Results                []struct{ As, Action, Status, Key, Epic, Error, Note string }
	status                 app.AppCallStatus
	summary                string
}

// states gives the status of each result.
func (a batchReply) states() string {
	out := make([]string, len(a.Results))
	for i, r := range a.Results {
		out[i] = r.Status
	}
	return strings.Join(out, " ")
}

func call(action, args string) string {
	return fmt.Sprintf(`{"action":%q,"args":%s}`, action, args)
}

func named(as, action, args string) string {
	return fmt.Sprintf(`{"as":%q,"action":%q,"args":%s}`, as, action, args)
}

// batch runs item.batch. more are fields of its args.
func (r *builtinRig) batch(id string, calls []string, more ...string) batchReply {
	r.t.Helper()
	args := fmt.Sprintf(`{"id":%q,"calls":[%s]%s}`, id, strings.Join(calls, ","), strings.Join(more, ""))
	res, err := r.run(r.t.Context(), "item.batch", args, "")
	if err != nil {
		r.t.Fatal(err)
	}
	out := batchReply{status: res.Status, summary: res.Summary}
	if res.Data != nil {
		if err := json.Unmarshal(res.Data, &out); err != nil {
			r.t.Fatal(err)
		}
	}
	return out
}

// done is batch for a batch that has all calls done.
func (r *builtinRig) done(id string, calls ...string) batchReply {
	r.t.Helper()
	out := r.batch(id, calls)
	if out.status != app.AppCallOK {
		r.t.Fatalf("batch %s: %s %s", id, out.status, out.summary)
	}
	return out
}

func (r *builtinRig) item(key string) source.Item {
	r.t.Helper()
	it, err := r.board.Item(key)
	if err != nil {
		r.t.Fatal(err)
	}
	return it.Item
}

func (r *builtinRig) status(key string) string {
	r.t.Helper()
	return r.view(key).Status
}

func (r *builtinRig) label(names ...string) {
	r.t.Helper()
	s, err := r.board.Project("ABC")
	if err != nil {
		r.t.Fatal(err)
	}
	for _, name := range names {
		if _, err := r.tracker.(source.LabelManager).CreateLabel(r.t.Context(), s.Summary.Ref, name, "#112233"); err != nil {
			r.t.Fatal(err)
		}
	}
}

func TestBatchEpicPlan(t *testing.T) {
	r := newBuiltinRig(t, "ABC")
	r.changes()
	calls := []string{named("e", "epic.create", `{"project":"ABC","title":"Plan"}`)}
	for n := 1; n <= 20; n++ {
		calls = append(calls, named(fmt.Sprintf("i%d", n), "item.create", fmt.Sprintf(`{"project":"ABC","title":"T%d","epic":"@e"}`, n)))
	}
	calls = append(calls, named("s1", "item.create", `{"project":"ABC","title":"Part one","parent":"@i1"}`),
		named("s2", "item.create", `{"project":"ABC","title":"Part two","parent":"@i1"}`))
	blocks := func(a, b int) {
		calls = append(calls, call("item.relate", fmt.Sprintf(`{"key":"@i%d","kind":"blockedBy","other":"@i%d"}`, a, b)))
	}
	for n := 2; n <= 20; n++ {
		blocks(n, n-1)
	}
	for n := 3; n <= 20; n++ {
		blocks(n, n-2)
	}
	blocks(20, 1)

	out := r.done("plan-of-work", calls...)
	if !out.Atomic || out.Replayed || out.Applied != len(calls) || len(out.Results) != 61 {
		t.Fatalf("answer = %+v", out)
	}
	var keys []string
	for _, x := range out.Results[1:23] {
		keys = append(keys, x.Key)
	}
	want := make([]string, 22)
	for n := range want {
		want[n] = fmt.Sprintf("ABC-%d", n+1)
	}
	if !slices.Equal(keys, want) || out.Results[0].Epic == "" {
		t.Errorf("keys = %v, epic %q", keys, out.Results[0].Epic)
	}
	if got := r.relations("ABC-3"); !strings.Contains(got, "blockedBy ABC-2 false") || !strings.Contains(got, "blockedBy ABC-1 false") {
		t.Errorf("relations of ABC-3 = %q", got)
	}
	if first, part := r.item("ABC-1"), r.item("ABC-21"); first.EpicID != out.Results[0].Epic || part.ParentID != first.ID {
		t.Errorf("epic %q, parent %q", first.EpicID, part.ParentID)
	}
	kinds := map[string]int{}
	for _, row := range r.changes() {
		kind, _, _ := strings.Cut(row, " ")
		kinds[kind]++
	}
	wantKinds := map[string]int{"epic.created": 1, "item.created": 22, "epic.item_added": 20, "item.updated": 38}
	if fmt.Sprint(kinds) != fmt.Sprint(wantKinds) {
		t.Errorf("rows = %v", kinds)
	}

	again := r.done("plan-of-work", calls...)
	for n := range out.Results {
		out.Results[n].Note = "" // a receipt has no note of a folder
	}
	if !again.Replayed || fmt.Sprint(again.Results) != fmt.Sprint(out.Results) {
		t.Errorf("second send = %+v", again)
	}
	if rows := r.changes(); len(rows) != 0 {
		t.Errorf("second send wrote %v", rows)
	}
	other := r.batch("plan-of-work", calls[:1])
	if other.status != app.AppCallNotAllowed || !strings.Contains(other.summary, "other calls") {
		t.Errorf("other calls = %s %s", other.status, other.summary)
	}
}

func TestBatchRollsBack(t *testing.T) {
	for _, c := range []struct{ name, last, says string }{
		{"the check of a call", call("item.setStatus", `{"key":"@i1","status":"Nowhere"}`), "no status Nowhere"},
		{"the store", call("item.edit", `{"key":"@i1","title":"Late","revision":1}`), "Call 20 (item.edit)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newBuiltinRig(t, "ABC")
			r.changes()
			var calls []string
			for n := 1; n < 19; n++ {
				calls = append(calls, named(fmt.Sprintf("i%d", n), "item.create", `{"project":"ABC","title":"T"}`))
			}
			calls = append(calls, call("item.edit", `{"key":"@i1","title":"New"}`), c.last)
			for range 2 { // no receipt stays
				out := r.batch("one-bad-call", calls)
				if out.status != app.AppCallFailed || !strings.Contains(out.summary, c.says) || out.Applied != 0 || out.Replayed {
					t.Fatalf("answer = %s %s %+v", out.status, out.summary, out)
				}
				if want := strings.Repeat("undone ", 19) + "failed"; out.states() != want {
					t.Fatalf("states = %q", out.states())
				}
			}
			if rows := r.changes(); len(rows) != 0 {
				t.Errorf("rows = %v", rows)
			}
			if made := r.do("", "item.create", `{"project":"ABC","title":"First"}`); made["key"] != "ABC-1" {
				t.Errorf("next key = %v", made["key"])
			}
		})
	}
}

func TestBatchSeesEarlierCalls(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(r *builtinRig)
		calls []string
		says  string // empty: all calls are done
		check func(t *testing.T, r *builtinRig)
	}{
		{name: "two label changes keep both", setup: func(r *builtinRig) {
			r.label("one", "two")
			r.do("", "item.create", `{"project":"ABC","title":"A"}`)
		}, calls: []string{call("item.setLabels", `{"key":"ABC-1","add":["one"]}`), call("item.setLabels", `{"key":"ABC-1","add":["two"]}`)},
			check: func(t *testing.T, r *builtinRig) {
				if got := r.item("ABC-1").Labels; !slices.Equal(got, []string{"one", "two"}) {
					t.Errorf("labels = %v", got)
				}
			}},
		{name: "an intake edit with a label, then accept and queue", setup: func(r *builtinRig) {
			r.label("one")
			startLabel(r.rig, "go")
			r.write("", "intake.create", `{"project":"ABC","title":"Report"}`)
		}, calls: []string{call("intake.edit", `{"project":"ABC","id":"ABC-1","patch":{"labels":["one"]}}`),
			call("intake.accept", `{"project":"ABC","id":"ABC-1","queue":true,"comment":"Go."}`)},
			check: func(t *testing.T, r *builtinRig) {
				if got := r.item("ABC-1").Labels; !slices.Equal(got, []string{"go", "one"}) {
					t.Errorf("labels = %v", got)
				}
			}},
		{name: "a new intake item is accepted and done", setup: func(r *builtinRig) { startLabel(r.rig, "go") }, calls: []string{
			named("a", "intake.create", `{"project":"ABC","title":"One"}`), named("b", "intake.create", `{"project":"ABC","title":"Two"}`),
			call("intake.accept", `{"project":"ABC","id":"@a","queue":true}`), call("intake.accept", `{"project":"ABC","id":"@b","queue":true}`),
			call("item.setStatus", `{"key":"@a","status":"done"}`), call("intake.merge", `{"project":"ABC","id":"ABC-9","of":"@a"}`)},
			says: "No intake item ABC-9"},
		{name: "a parent closes after its sub-item", setup: func(r *builtinRig) {
			r.do("", "item.create", `{"project":"ABC","title":"Parent"}`)
			r.do("", "item.create", `{"project":"ABC","title":"Part","parent":"ABC-1"}`)
		}, calls: []string{call("item.setStatus", `{"key":"ABC-2","status":"done"}`), call("item.setStatus", `{"key":"ABC-1","status":"done"}`)},
			check: func(t *testing.T, r *builtinRig) {
				if got := r.status("ABC-1"); got != "Done" {
					t.Errorf("status = %q", got)
				}
			}},
		{name: "a new sub-item keeps its parent open", setup: func(r *builtinRig) {
			r.do("", "item.create", `{"project":"ABC","title":"Parent"}`)
		}, calls: []string{call("item.create", `{"project":"ABC","title":"Part","parent":"ABC-1"}`),
			call("item.setStatus", `{"key":"ABC-1","status":"done"}`)}, says: "ABC-1 has 1 open sub-item"},
		{name: "the status of a new parent takes its new sub-items", calls: []string{
			named("p", "item.create", `{"project":"ABC","title":"Parent"}`), call("item.create", `{"project":"ABC","title":"Part","parent":"@p"}`),
			call("item.setStatus", `{"key":"@p","status":"done","subItems":true}`), call("item.start", `{"key":"@p"}`),
			call("item.update", `{"key":"@p","relations":[{"kind":"relatesTo","item":{"key":"@p2"}}]}`)}, says: "no earlier call makes @p2"},
		{name: "the sub-items of a new parent close with it", calls: []string{
			named("p", "item.create", `{"project":"ABC","title":"Parent"}`), call("item.create", `{"project":"ABC","title":"Part","parent":"@p"}`),
			named("o", "item.create", `{"project":"ABC","title":"Other"}`), call("item.setStatus", `{"key":"@p","status":"done","subItems":true}`),
			call("item.update", `{"key":"@p","relations":[{"kind":"relatesTo","item":{"key":"@o"}}]}`)},
			check: func(t *testing.T, r *builtinRig) {
				if got := r.status("ABC-2"); got != "Done" {
					t.Errorf("status = %q", got)
				}
				if got := r.relations("ABC-1"); got != "relatesTo ABC-3 false" {
					t.Errorf("relations = %q", got)
				}
			}},
		{name: "an epic is made, filled and posted", calls: []string{
			named("e", "epic.create", `{"project":"ABC","title":"Plan"}`), named("a", "item.create", `{"project":"ABC","title":"A"}`),
			call("epic.addItems", `{"epic":"@e","keys":["@a"]}`), call("epic.update", `{"epic":"@e","health":"at_risk","note":"Slow."}`),
			call("item.setEpic", `{"key":"@a","epic":"none"}`), call("item.setEpic", `{"key":"@a","epic":"@e"}`),
			call("epic.removeItems", `{"project":"ABC","keys":["@a"]}`)},
			check: func(t *testing.T, r *builtinRig) {
				if got := r.item("ABC-1").EpicID; got != "" {
					t.Errorf("epic = %q", got)
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newBuiltinRig(t, "ABC")
			if c.setup != nil {
				c.setup(r)
			}
			out := r.batch("sees-earlier", c.calls)
			if c.says == "" && out.status != app.AppCallOK || c.says != "" && !strings.Contains(out.summary, c.says) {
				t.Fatalf("answer = %s %s", out.status, out.summary)
			}
			if c.check != nil {
				c.check(t, r)
			}
		})
	}
}

func startLabel(r *rig, name string) {
	r.t.Helper()
	_, err := r.settings.Edit(r.t.Context(), event.Actor{Type: event.ActorHuman}, settings.Agents, func(v map[string]any) error {
		v["startLabel"] = name
		return nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

func TestBatchNames(t *testing.T) {
	r := newBuiltinRig(t, "ABC")
	create := named("a", "item.create", `{"project":"ABC","title":"A"}`)
	for _, c := range []struct {
		name  string
		calls []string
		says  string
	}{
		{"not known", []string{call("item.start", `{"key":"@a"}`)}, "no earlier call makes @a"},
		{"later", []string{call("epic.addItems", `{"epic":"x","keys":["@a"]}`), create}, "no earlier call makes @a"},
		{"two times", []string{create, create}, `the name "a" must be new`},
		{"of a call that makes nothing", []string{named("a", "item.start", `{"key":"ABC-1"}`), call("item.start", `{"key":"@a"}`)},
			"no earlier call makes @a"},
	} {
		if out := r.batch("some-names", c.calls); out.status != app.AppCallNotAllowed || !strings.Contains(out.summary, c.says) {
			t.Errorf("%s: %s %s", c.name, out.status, out.summary)
		}
	}
}

func TestBatchRefuses(t *testing.T) {
	r := newBuiltinRig(t, "ABC")
	r.load(time.Now()) // the linked project FAKE
	r.do("", "item.create", `{"project":"ABC","title":"One"}`)
	r.do("", "epic.create", `{"project":"ABC","title":"Big"}`)
	r.changes()
	many := func(n int, args string) []string {
		return slices.Repeat([]string{call("item.create", args)}, n)
	}
	comment := call("item.comment", `{"key":"ABC-1","body":"x"}`)
	for _, c := range []struct {
		name  string
		calls []string
		says  string
	}{
		{"an action that is not in the list", []string{call("item.closeSubItems", `{"key":"ABC-1"}`)}, "a batch cannot do this action"},
		{"an unknown arg", []string{comment, call("item.comment", `{"key":"ABC-1","body":"x","force":true}`)}, "Unknown arg force"},
		{"an unknown field of a call", []string{`{"action":"item.start","arg":{}}`}, "Unknown arg calls.arg"},
		{"two accounts", []string{comment, call("item.comment", `{"key":"FAKE-1","body":"x"}`)}, "one tracker account"},
		{"501 calls", many(501, `{"project":"ABC","title":"x"}`), "Give 1 to 500 calls"},
		{"501 operations", append(many(250, `{"project":"ABC","title":"x","epic":"Big"}`), comment), "501 operations"},
		{"a worktree", []string{call("item.create", `{"project":"ABC","title":"x","worktree":"here"}`)}, "takes no worktree"},
		{"no calls", nil, "Give 1 to 500 calls"},
	} {
		if out := r.batch("is-refused", c.calls); out.status != app.AppCallNotAllowed || !strings.Contains(out.summary, c.says) {
			t.Errorf("%s: %s %s", c.name, out.status, out.summary)
		}
	}
	if out := r.batch("short", []string{comment}); !strings.Contains(out.summary, "8 to 64 characters") {
		t.Errorf("a short id: %s", out.summary)
	}
	if rows := r.changes(); len(rows) != 0 {
		t.Errorf("rows = %v", rows)
	}
}

func TestBatchBinds(t *testing.T) {
	create := call("item.create", `{"project":"ABC","title":"One"}`)
	for _, c := range []struct {
		name, root, more string
		calls            []string
		bound            int
		note             string
	}{
		{"a new item", "/w", "", []string{create}, 1, ""},
		{"a dry run", "/w", `,"dryRun":true`, []string{create}, 0, ""},
		{"a rollback", "/w", "", []string{create, call("item.edit", `{"key":"ABC-1"}`)}, 0, ""},
		{"no workspace root", "", "", []string{create}, 0, "No worktree binding: the project ABC has no workspace root"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newBuiltinRig(t, "ABC")
			err := r.settings.EditProject(t.Context(), event.Actor{Type: event.ActorHuman}, "ABC", func(project, _ map[string]any) ([]string, error) {
				project["orcaRoot"] = c.root
				return []string{"orcaRoot"}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			out := r.batch("with-folders", c.calls, c.more)
			bindings, err := fleet.NewCollection[binding.WorktreeBinding](r.store, binding.CollectionWorktreeBindings, device).All()
			if err != nil {
				t.Fatal(err)
			}
			if len(bindings) != c.bound {
				t.Errorf("bindings = %+v, answer %s", bindings, out.summary)
			}
			if got := out.Results[0].Note; !strings.HasPrefix(got, c.note) || (c.note == "") != (got == "") {
				t.Errorf("note = %q", got)
			}
		})
	}
}

func TestBatchDryRun(t *testing.T) {
	r := newBuiltinRig(t, "ABC")
	r.changes()
	create := named("a", "item.create", `{"project":"ABC","title":"One"}`)
	bad := r.batch("try-it-first", []string{create, call("item.setStatus", `{"key":"@a","status":"Nowhere"}`), call("item.start", `{"key":"@a"}`),
		call("item.start", `{"key":"ABC-9"}`)}, `,"dryRun":true`)
	if bad.status != app.AppCallFailed || bad.states() != "ok failed ok failed" || bad.Applied != 0 {
		t.Errorf("errors = %s %q", bad.status, bad.states())
	}
	stale := r.batch("try-it-first", []string{create, call("item.edit", `{"key":"@a","title":"New"}`),
		call("item.edit", `{"key":"@a","title":"Late","revision":1}`)}, `,"dryRun":true`)
	if stale.status != app.AppCallFailed || stale.states() != "ok ok failed" {
		t.Errorf("an error of the store = %s %q", stale.status, stale.states())
	}
	good := r.batch("try-it-first", []string{create}, `,"dryRun":true`)
	if good.status != app.AppCallOK || good.summary != "The batch is good. Nothing changed." || good.Replayed {
		t.Errorf("good = %s %s", good.status, good.summary)
	}
	if rows := r.changes(); len(rows) != 0 {
		t.Errorf("rows = %v", rows)
	}
	if out := r.done("try-it-first", create); out.Replayed || out.Results[0].Key != "ABC-1" {
		t.Errorf("the real run = %+v", out)
	}
}

func TestBatchOneRead(t *testing.T) {
	for _, key := range []string{"ABC-1", "FAKE-1"} {
		t.Run(key, func(t *testing.T) {
			r := newBuiltinRig(t, "ABC")
			r.load(time.Now())
			r.do("", "item.create", `{"project":"ABC","title":"One"}`)
			var calls []string
			for n := range 20 {
				calls = append(calls, call("item.setPriority", fmt.Sprintf(`{"key":%q,"priority":%q}`, key, []string{"low", "high"}[n%2])))
			}
			reads := func() (n int) {
				r.mu.Lock()
				defer r.mu.Unlock()
				for _, read := range r.reads {
					if !read.Hint {
						n++
					}
				}
				return n
			}
			before := reads()
			r.done("twenty-changes", calls...)
			if got := reads() - before; got != 1 {
				t.Errorf("reads = %d", got)
			}
		})
	}
}

// titles gives the number of items of the linked tracker with each title.
func (r *builtinRig) titles() string {
	r.t.Helper()
	items, err := r.f.Items(r.t.Context(), r.project().Ref, time.Time{}, 100)
	if err != nil {
		r.t.Fatal(err)
	}
	n := map[string]int{}
	for _, i := range items {
		if strings.HasPrefix(i.Title, "new ") {
			n[i.Title]++
		}
	}
	return fmt.Sprint(n)
}

func TestBatchLinked(t *testing.T) {
	create := func(as, title string) string {
		return named(as, "item.create", fmt.Sprintf(`{"project":"FAKE","title":%q}`, title))
	}

	t.Run("a failed and a slow call", func(t *testing.T) {
		r := newBuiltinRig(t, "ABC")
		r.load(time.Now())
		r.linked.create = func(title string) error {
			switch title {
			case "new bad":
				return errors.New("the tracker says no")
			case "new slow":
				r.late.Add(int64(40 * time.Second))
			}
			return nil
		}
		r.changes()
		calls := []string{create("a", "new one"), call("item.setStatus", `{"key":"@a","status":"done"}`), create("b", "new bad"),
			call("item.start", `{"key":"@b"}`), create("c", "new slow"), create("d", "new last")}
		first := r.batch("for-a-linked-one", calls)
		if first.Atomic || !first.More || first.Replayed || first.status != app.AppCallFailed || first.Applied != 3 ||
			first.states() != "ok ok failed notRun ok notRun" || !strings.Contains(first.summary, "Send the same batch again") {
			t.Fatalf("first = %s %s %+v", first.status, first.summary, first)
		}
		// The row of OverSire names the batch and the call.
		r.writer.Flush(t.Context())
		page, err := r.events.Log().Page(t.Context(), event.Query{After: r.seen, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(page.Rows, func(row event.Row) bool {
			return row.Kind == "item.state_changed" && row.Corr == "for-a-linked-one" && strings.HasSuffix(row.ID, ":1")
		}) {
			t.Errorf("rows = %+v", page.Rows)
		}
		second := r.batch("for-a-linked-one", calls)
		if second.More || second.Replayed || second.states() != "ok ok failed notRun ok ok" || second.Results[0].Key != first.Results[0].Key {
			t.Fatalf("second = %s %+v", second.summary, second)
		}
		third := r.batch("for-a-linked-one", calls)
		if !third.Replayed || third.states() != second.states() {
			t.Errorf("third = %+v", third)
		}
		if got := r.titles(); got != "map[new last:1 new one:1 new slow:1]" {
			t.Errorf("items = %s", got)
		}
		if other := r.batch("for-a-linked-one", calls[:1]); other.status != app.AppCallNotAllowed {
			t.Errorf("other calls = %s %s", other.status, other.summary)
		}
	})

	t.Run("the daemon stops in a call", func(t *testing.T) {
		r := newBuiltinRig(t, "ABC")
		r.load(time.Now())
		r.linked.create = func(title string) error {
			r.saved.down.Store(title == "new two")
			return nil
		}
		calls := []string{create("a", "new one"), create("b", "new two"), create("c", "new three")}
		if out := r.batch("stops-in-a-call", calls); out.status != app.AppCallFailed || out.summary != "the daemon stops" {
			t.Fatalf("first = %s %s", out.status, out.summary)
		}
		r.saved.down.Store(false)
		out := r.batch("stops-in-a-call", calls)
		if out.states() != "ok failed ok" || out.Results[1].Error != "The change can be made already. Check it." {
			t.Errorf("second = %+v", out)
		}
		if got := r.titles(); got != "map[new one:1 new three:1 new two:1]" {
			t.Errorf("items = %s", got)
		}
	})

	t.Run("a new intake item is accepted", func(t *testing.T) {
		r := newBuiltinRig(t, "ABC")
		r.load(time.Now())
		out := r.done("linked-intake", named("n", "intake.create", `{"project":"FAKE","title":"Report"}`),
			call("intake.accept", `{"project":"FAKE","id":"@n"}`), named("e", "epic.create", `{"project":"FAKE","title":"Plan"}`),
			call("epic.addItems", `{"epic":"@e","keys":["FAKE-1"]}`))
		if out.Atomic || out.Results[0].Key == "" || out.Results[2].Epic == "" {
			t.Errorf("answer = %+v", out)
		}
	})

	t.Run("a dry run", func(t *testing.T) {
		r := newBuiltinRig(t, "ABC")
		r.load(time.Now())
		out := r.batch("linked-dry-run", []string{create("a", "new one"), call("item.start", `{"key":"FAKE-99"}`),
			call("item.start", `{"key":"FAKE-1"}`)}, `,"dryRun":true`)
		if out.states() != "ok failed ok" {
			t.Errorf("states = %q", out.states())
		}
		if got := r.titles(); got != "map[]" {
			t.Errorf("items = %s", got)
		}
	})
}

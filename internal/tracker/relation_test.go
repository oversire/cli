package tracker_test

import (
	"errors"
	"testing"

	"github.com/oversire/cli/internal/tracker"
)

// relations is the kind and the key of each relation of the item.
func (f *fixture) relations(id string) []string {
	f.t.Helper()
	got, err := f.s.Relations(f.ctx(), []string{id})
	f.ok(err)
	var out []string
	for _, r := range got[id] {
		out = append(out, r.Kind+" "+r.Other.Key)
	}
	return out
}

func related(kind, id string) []tracker.Relation {
	return []tracker.Relation{{Kind: kind, Other: tracker.Ref{ID: id}}}
}

func TestRelateBothSides(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ kind, here, there string }{
		{tracker.BlockedBy, "blockedBy ABC-2", "blocks ABC-1"},
		{tracker.Blocks, "blocks ABC-2", "blockedBy ABC-1"},
		{tracker.RelatesTo, "relatesTo ABC-2", "relatesTo ABC-1"},
		{tracker.Duplicate, "duplicate ABC-2", "duplicate ABC-1"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			a, b := f.create(f.project, "a"), f.create(f.project, "b")
			add := tracker.Relate{Item: a.ID, Add: related(tc.kind, b.ID)}
			f.apply(add, add)
			same(t, "a", f.relations(a.ID), []string{tc.here})
			same(t, "b", f.relations(b.ID), []string{tc.there})
			same(t, "rows", said(f.rows(a.Key))[1:], []string{`item.updated | relations | {"fields":["relations"]}`})
			f.refused(tracker.ErrCycle, tracker.Relate{Item: a.ID, Add: related(tc.kind, a.ID)})
		})
	}
}

func TestUnrelateFromEachSide(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a, b := f.create(f.project, "a"), f.create(f.project, "b")
	for name, remove := range map[string]tracker.Relate{
		"same side":  {Item: a.ID, Remove: related(tracker.BlockedBy, b.ID)},
		"other side": {Item: b.ID, Remove: related(tracker.Blocks, a.ID)},
		"no kind":    {Item: b.ID, Remove: related("", a.ID)},
	} {
		t.Run(name, func(t *testing.T) {
			f.apply(tracker.Relate{Item: a.ID, Add: related(tracker.BlockedBy, b.ID)})
			f.apply(remove, remove)
			same(t, "a", f.relations(a.ID), nil)
			same(t, "b", f.relations(b.ID), nil)
		})
	}
}

func TestRelateCycle(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a, b, c := f.create(f.project, "a"), f.create(f.project, "b"), f.create(f.project, "c")
	f.apply(tracker.Relate{Item: b.ID, Add: related(tracker.BlockedBy, a.ID)},
		tracker.Relate{Item: b.ID, Add: related(tracker.Blocks, c.ID)})
	f.refused(tracker.ErrCycle, tracker.Relate{Item: a.ID, Add: related(tracker.BlockedBy, c.ID)})
	f.refused(tracker.ErrCycle, tracker.Relate{Item: c.ID, Add: related(tracker.Blocks, a.ID)})
	// A relation with no direction closes no cycle.
	f.apply(tracker.Relate{Item: a.ID, Add: related(tracker.RelatesTo, c.ID)})
}

func TestRelateAcrossProjects(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{tracker.BlockedBy, tracker.Blocks, tracker.RelatesTo, tracker.Duplicate} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			other, _ := f.newProject("TREBI")
			a, b := f.create(f.project, "a"), f.create(other, "b")
			changes := f.s.Changes(f.ctx())
			f.apply(tracker.Relate{Item: a.ID, Add: related(kind, b.ID)})
			if len(changes) != 2 {
				t.Errorf("%d signals, want one for each project", len(changes))
			}
			back := map[string]string{tracker.BlockedBy: tracker.Blocks, tracker.Blocks: tracker.BlockedBy}[kind]
			if back == "" {
				back = kind
			}
			same(t, "reverse", f.relations(b.ID), []string{back + " ABC-1"})
			f.apply(tracker.DeleteItem{Item: b.ID})
			same(t, "deleted", f.relations(a.ID), nil)
			f.apply(tracker.RestoreItem{Item: b.ID})
			same(t, "restored", f.relations(a.ID), []string{kind + " TREBI-1"})
			f.apply(tracker.Relate{Item: b.ID, Remove: related(back, a.ID)})
			same(t, "removed", f.relations(a.ID), nil)
		})
	}
}

func TestRelateCycleAcrossProjects(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	second, _ := f.newProject("B")
	third, _ := f.newProject("C")
	a, b, c := f.create(f.project, "a"), f.create(second, "b"), f.create(third, "c")
	f.apply(tracker.Relate{Item: a.ID, Add: related(tracker.Blocks, b.ID)},
		tracker.Relate{Item: b.ID, Add: related(tracker.Blocks, c.ID)})
	before := len(f.rows(c.Key))
	f.refused(tracker.ErrCycle, tracker.Relate{Item: c.ID, Add: append(related(tracker.RelatesTo, a.ID),
		related(tracker.Blocks, a.ID)...)})
	same(t, "c", f.relations(c.ID), []string{"blockedBy B-1"})
	if len(f.rows(c.Key)) != before {
		t.Error("the refused batch wrote a row")
	}
}

func TestLinkedRelation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.create(f.project, "a")
	dce := tracker.Ref{ID: "v1", Key: "DCE-1", Project: "p1", Account: "bigtimer:x", URL: "https://example.com/DCE-1"}
	f.apply(tracker.Relate{Item: a.ID, Add: []tracker.Relation{{Kind: tracker.BlockedBy, Linked: true, Other: dce}}})
	got, err := f.s.Relations(f.ctx(), []string{a.ID})
	f.ok(err)
	if r := got[a.ID]; len(r) != 1 || r[0].Kind != tracker.BlockedBy || !r[0].Linked || r[0].Other != dce {
		t.Errorf("relations = %+v", r)
	}
	linked, err := f.s.LinkedRelations(f.ctx())
	f.ok(err)
	if len(linked) != 1 || linked[0].Item != dce || linked[0].Kind != tracker.Blocks || linked[0].Other.Key != a.Key {
		t.Errorf("linked = %+v", linked)
	}
	// A linked item ends the walk of a chain.
	f.apply(tracker.Relate{Item: a.ID, Add: []tracker.Relation{{Kind: tracker.Blocks, Linked: true, Other: dce}}})
	f.apply(tracker.Relate{Item: a.ID, Remove: []tracker.Relation{{Linked: true, Other: dce}}})
	same(t, "removed", f.relations(a.ID), nil)
	_, err = f.s.Apply(f.ctx(), tracker.Batch{Ops: []tracker.Op{
		tracker.Relate{Item: a.ID, Add: []tracker.Relation{{Kind: tracker.Blocks, Linked: true}}}}})
	if !errors.Is(err, tracker.ErrInvalid) {
		t.Errorf("error = %v", err)
	}
}

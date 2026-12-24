package bigtimer_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
)

func TestConformance(t *testing.T) {
	ctx, s := context.Background(), newServer(t)
	s.add("p1", "open", nil)
	s.add("p1", "shipped", obj{"status": "done"})
	mk := func(sc providertest.Scenario) (provider.Provider, error) {
		key := token
		if sc == providertest.Unauthorized {
			key = "btk_bad"
		}
		return adapter(t, s.URL, key, &clock{at: time.Unix(1_790_000_000, 0)}).raw, nil
	}
	if err := providertest.Provider(ctx, mk); err != nil {
		t.Error(err)
	}
	p, _ := mk(providertest.Normal)
	if err := providertest.Tracker(ctx, p.(provider.Tracker)); err != nil {
		t.Error(err)
	}
	want := "dates epicHealth epics estimate itemKeys itemSearch liveFeed relations subItems timeline"
	var got []string
	for _, c := range provider.Capabilities(p) {
		got = append(got, string(c))
	}
	if strings.Join(got, " ") != want {
		t.Error(got)
	}
}

func TestWrites(t *testing.T) {
	localZone(t, 14)
	ctx := context.Background()
	str := func(s string) *string { return &s }
	midnight := func(day int) time.Time { return time.Date(2026, 11, day, 0, 0, 0, 0, time.Local).UTC() }
	zero := time.Time{}
	item := wire.ItemRef{ID: "u1"}
	epic := provider.Epic{ID: "u2"}
	update := func(p wire.ItemPatch) func(*adapterType) error {
		return func(a *adapterType) error { return a.Update(ctx, item, p) }
	}
	updateEpic := func(p provider.EpicPatch) func(*adapterType) error {
		return func(a *adapterType) error { _, err := a.UpdateEpic(ctx, epic, p); return err }
	}
	create := func(d provider.ItemDraft) func(*adapterType) error {
		return func(a *adapterType) error {
			_, err := a.Create(ctx, wire.ProjectRef{ID: "p1"}, d)
			return err
		}
	}
	const patch, get = "PATCH /v1/issues/u1 ", "GET /v1/issues/u2"
	state := func(s provider.EpicState, native string) (row struct {
		name string
		call func(*adapterType) error
		want []string
		err  string
	}) {
		row.name, row.call = "epic "+string(s), updateEpic(provider.EpicPatch{State: &s})
		row.want = []string{`PATCH /v1/issues/u2 {"status":"` + native + `"}`, get}
		return row
	}
	rows := []struct {
		name string
		call func(*adapterType) error
		want []string
		err  string
	}{
		{name: "create", call: create(provider.ItemDraft{Title: "t"}), want: []string{`POST /v1/issues {"project_uuid":"p1","title":"t"}`}},
		{name: "create with all", call: create(provider.ItemDraft{Title: "t", BodyMarkdown: "b", Status: "done", Parent: "u1", StartDate: "2026-11-01", DueDate: "2026-11-02", Estimate: " xl "}),
			want: []string{`POST /v1/issues {"details":"b","due_date":"2026-11-02","parent_uuid":"u1","project_uuid":"p1","size":"XL","start_date":"2026-11-01","status":"done","title":"t"}`}},
		{name: "create priority", call: create(provider.ItemDraft{Priority: "high"}), err: "Not supported: priority"},
		{name: "create labels", call: create(provider.ItemDraft{Labels: []string{"l"}}), err: "Not supported: labels"},
		{name: "create size", call: create(provider.ItemDraft{Estimate: "XS"}), err: "Big Timer sizes: S, M, L, XL."},
		{name: "empty patch", call: update(wire.ItemPatch{})},
		{name: "update then assign", call: update(wire.ItemPatch{Title: str("n"), Status: str("done"), Estimate: str("s"), Assignees: []string{"m1", "m2"}}),
			want: []string{patch + `{"size":"S","status":"done","title":"n"}`, `POST /v1/issues/u1/assign {"member":"m1"}`}},
		{name: "clear", call: update(wire.ItemPatch{BodyMarkdown: str(""), StartDate: str(""), DueDate: str(""), Estimate: str(""), Parent: str(""), Assignees: []string{}}),
			want: []string{patch + `{"details":null,"due_date":null,"parent_uuid":"","size":null,"start_date":null}`, `POST /v1/issues/u1/assign {"member":null}`}},
		{name: "update priority", call: update(wire.ItemPatch{Priority: str("")}), err: "Not supported: priority"},
		{name: "update labels", call: update(wire.ItemPatch{Labels: []string{}}), err: "Not supported: labels"},
		{name: "update size", call: update(wire.ItemPatch{Title: str("n"), Estimate: str("huge")}), err: "Big Timer sizes: S, M, L, XL."},
		{name: "comment", call: func(a *adapterType) error { return a.Comment(ctx, item, "hi") }, want: []string{`POST /v1/issues/u1/comments {"body":"hi"}`}},
		{name: "assign me, then there already", call: func(a *adapterType) error {
			return errors.Join(a.AssignMe(ctx, item), a.AssignMe(ctx, item))
		}, want: []string{"GET /v1/me", "GET /v1/issues/u1", `POST /v1/issues/u1/assign {"member":"m1"}`, "GET /v1/me", "GET /v1/issues/u1"}},
		{name: "create epic", call: func(a *adapterType) error {
			_, err := a.CreateEpic(ctx, wire.ProjectRef{ID: "p1"}, provider.EpicDraft{Title: "e", Goal: "g", Lead: "m1", StartDate: midnight(1), TargetDate: midnight(30)})
			return err
		}, want: []string{`POST /v1/issues {"details":"g","due_date":"2026-11-30","kind":"epic","project_uuid":"p1","start_date":"2026-11-01","status":"open","title":"e"}`,
			`POST /v1/issues/u3/assign {"member":"m1"}`}},
		{name: "empty epic patch", call: updateEpic(provider.EpicPatch{}), want: []string{get}},
		{name: "epic fields", call: updateEpic(provider.EpicPatch{Title: str("n"), Goal: str("g"), Lead: str("m1"), TargetDate: new(midnight(5))}),
			want: []string{`PATCH /v1/issues/u2 {"details":"g","due_date":"2026-11-05","title":"n"}`, `POST /v1/issues/u2/assign {"member":"m1"}`, get}},
		{name: "epic clear", call: updateEpic(provider.EpicPatch{Goal: str(""), Lead: str(""), StartDate: &zero, TargetDate: &zero}),
			want: []string{`PATCH /v1/issues/u2 {"details":null,"due_date":null,"start_date":null}`, `POST /v1/issues/u2/assign {"member":null}`, get}},
		state(provider.EpicPlanned, "open"),
		state(provider.EpicActive, "in_progress"),
		state(provider.EpicPaused, "blocked"),
		state(provider.EpicDone, "done"),
		state(provider.EpicCanceled, "cancelled"),
		{name: "set epic", call: func(a *adapterType) error { return a.SetEpic(ctx, item, "u2") }, want: []string{patch + `{"epic_uuid":"u2"}`}},
		{name: "no epic", call: func(a *adapterType) error { return a.SetEpic(ctx, item, "") }, want: []string{patch + `{"epic_uuid":null}`}},
		{name: "epic update", call: func(a *adapterType) error { return a.PostEpicUpdate(ctx, epic, "at_risk", "late") },
			want: []string{`POST /v1/issues/u2/comments {"body":"late","health":"at_risk"}`}},
		{name: "epic update with no health", call: func(a *adapterType) error { return a.PostEpicUpdate(ctx, epic, "", "ok") },
			want: []string{`POST /v1/issues/u2/comments {"body":"ok"}`}},
	}
	for _, c := range rows {
		s := newServer(t)
		s.add("p1", "item", nil)
		s.add("p1", "epic", obj{"kind": "epic"})
		err := c.call(adapter(t, s.URL, token, &clock{}))
		if c.err == "" && err != nil || c.err != "" && (err == nil || err.Error() != c.err) {
			t.Errorf("%s: %v", c.name, err)
		}
		if got := s.calls(); !slices.Equal(got, c.want) {
			t.Errorf("%s:\n%s", c.name, strings.Join(got, "\n"))
		}
	}
}

func TestRelate(t *testing.T) {
	ctx := context.Background()
	to := func(kind wire.RelationKind) []wire.ItemRelation {
		return []wire.ItemRelation{{Kind: kind, Item: wire.ItemRef{ID: "u2"}}}
	}
	const add, list, drop = `POST /v1/issues/u1/relations `, "GET /v1/issues/u1/relations", "DELETE /v1/issues/u1/relations/u3"
	body := func(kind string) string { return add + `{"issue":"u2","kind":"` + kind + `"}` }
	notFound := func(w http.ResponseWriter, _ *http.Request) { problem(w, 404, "not_found", "No.") }
	for _, c := range []struct {
		name        string
		link        []string // kind, from, to of u3
		fixed       string   // answers 404
		add, remove []wire.ItemRelation
		want        []string
		err         error
	}{
		{name: "adds first", link: []string{"relates", "u1", "u2"}, add: to(wire.RelBlocks), remove: to(wire.RelRelatesTo), want: []string{body("blocks"), list, drop}},
		{name: "blocked by", add: to(wire.RelBlockedBy), want: []string{body("blocked_by")}},
		{name: "relates", add: to(wire.RelRelatesTo), want: []string{body("relates")}},
		{name: "duplicate", add: to(wire.RelDuplicate), want: []string{body("duplicate_of")}},
		{name: "404 of an add", fixed: "POST /v1/issues/u1/relations", add: to(wire.RelBlocks), remove: to(wire.RelBlocks), want: []string{body("blocks")}, err: provider.ErrNotFound},
		{name: "404 of the list", fixed: list, remove: to(wire.RelBlocks), want: []string{list}, err: provider.ErrNotFound},
		{name: "404 of a delete", link: []string{"blocks", "u1", "u2"}, fixed: drop, remove: to(wire.RelBlocks), want: []string{list, drop}},
		{name: "the kind must match", link: []string{"blocks", "u1", "u2"}, remove: to(wire.RelBlockedBy), want: []string{list}},
		{name: "a duplicate from the other side", link: []string{"duplicates", "u2", "u1"}, remove: to(wire.RelDuplicate), want: []string{list, drop}},
		{name: "a missing link", remove: to(wire.RelBlocks), want: []string{list}},
		{name: "unknown kind", add: to(wire.RelBlocks), remove: to("clones"), err: provider.ErrUnsupported},
	} {
		s := newServer(t)
		s.add("p1", "item", nil)
		s.add("p1", "other", nil)
		if c.link != nil {
			s.link(c.link[0], c.link[1], c.link[2])
		}
		if c.fixed != "" {
			s.fixed[c.fixed] = notFound
		}
		err := adapter(t, s.URL, token, &clock{}).Relate(ctx, wire.ItemRef{ID: "u1"}, wire.RelationPatch{Add: c.add, Remove: c.remove})
		if !errors.Is(err, c.err) {
			t.Errorf("%s: %v", c.name, err)
		}
		if got := s.calls(); !slices.Equal(got, c.want) {
			t.Errorf("%s:\n%s", c.name, strings.Join(got, "\n"))
		}
	}
}

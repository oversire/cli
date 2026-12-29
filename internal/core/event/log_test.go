package event_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/store"
)

var day = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

func TestByTrace(t *testing.T) {
	db, log := open(t)
	one, two := "abcdef"+strings.Repeat("1", 26), "abcdef"+strings.Repeat("2", 26)
	for i, c := range []struct {
		trace string
		at    int
		priv  bool
	}{{trace: one, at: 3}, {trace: two, at: 1, priv: true}, {at: 2}, {trace: "abcd00" + strings.Repeat("0", 26), at: 0}} {
		emit(obs.WithTrace(context.Background(), c.trace), t, db, turn,
			event.Subject{ID: fmt.Sprintf("t:%d", i), At: day.Add(time.Duration(c.at) * time.Hour), Private: c.priv})
	}
	cases := []struct {
		prefix string
		limit  int
		want   string
		fails  error
	}{
		{prefix: "abcdef", want: "t:1 t:0"},
		{prefix: "ABCDEF", limit: 1, want: "t:1"},
		{prefix: one, want: "t:0"},
		{prefix: "ffffff", want: ""},
		{prefix: "abcde", fails: event.ErrBadTrace},
		{prefix: "ghijkl", fails: event.ErrBadTrace},
		{prefix: one + "1", fails: event.ErrBadTrace},
	}
	for _, c := range cases {
		rows, err := log.ByTrace(context.Background(), c.prefix, c.limit)
		if !errors.Is(err, c.fails) || ids(rows) != c.want {
			t.Fatalf("%q: %q %v", c.prefix, ids(rows), err)
		}
		if c.prefix == "abcdef" && !rows[0].Private {
			t.Fatal("the private mark is gone")
		}
	}
}

func TestPage(t *testing.T) {
	db, log := open(t)
	if _, _, err := log.SetLinks(context.Background(), []event.Link{{Item: "X-3", Parent: "X-1"}}); err != nil {
		t.Fatal(err)
	}
	emit(context.Background(), t, db, note{kind: "plan.started"}, event.Subject{ID: "t:1", Item: "X-1", At: day})
	emit(context.Background(), t, db, turn, event.Subject{ID: "t:2", Item: "X-2", Parent: "X-1", At: day.Add(time.Hour)})
	emit(context.Background(), t, db, note{kind: "git.commit"}, event.Subject{ID: "t:3", Item: "X-3", At: day.Add(2 * time.Hour), Project: "OverSire"})
	emit(context.Background(), t, db, turn, event.Subject{ID: "t:4", At: day.Add(3 * time.Hour)})

	cases := []struct {
		name       string
		q          event.Query
		want       string
		next, more int64
	}{
		{name: "all", want: "t:1 t:2 t:3 t:4", next: 4},
		{name: "item", q: event.Query{Item: "x-1"}, want: "t:1", next: 1},
		{name: "tree", q: event.Query{Item: "X-1", Tree: true}, want: "t:1 t:2 t:3", next: 3},
		{name: "with item", q: event.Query{WithItem: true}, want: "t:1 t:2 t:3", next: 3},
		{name: "project", q: event.Query{Project: "oversire"}, want: "t:3", next: 3},
		{name: "kinds", q: event.Query{Kinds: []string{"git.*", "plan.started"}}, want: "t:1 t:3", next: 3},
		{name: "since", q: event.Query{Since: day.Add(2 * time.Hour)}, want: "t:3 t:4", next: 4},
		{name: "after and limit", q: event.Query{After: 1, Limit: 2}, want: "t:2 t:3", next: 3, more: 1},
		{name: "nothing after", q: event.Query{After: 4}, next: 4},
		{name: "newest", q: event.Query{Newest: true, Limit: 2}, want: "t:4 t:3", next: 3, more: 1},
		{name: "before", q: event.Query{Newest: true, Before: 3}, want: "t:2 t:1", next: 1},
		{name: "newest of nothing", q: event.Query{Newest: true, Item: "X-7"}},
	}
	for _, c := range cases {
		p, err := log.Page(context.Background(), c.q)
		if err != nil || ids(p.Rows) != c.want || p.Next != c.next || p.More != (c.more == 1) || p.Head != 4 || p.Rows == nil {
			t.Errorf("%s: %q next %d more %v head %d %v", c.name, ids(p.Rows), p.Next, p.More, p.Head, err)
		}
	}
	if _, err := log.Page(context.Background(), event.Query{Item: "no key"}); err == nil {
		t.Error("a bad key has no error")
	}

	rows, err := log.Between(context.Background(), []string{"turn.ended"}, day.Add(time.Hour), day.Add(3*time.Hour), 10)
	if err != nil || len(rows) != 1 || rows[0].ID != "t:2" {
		t.Errorf("between: %+v %v", rows, err)
	}
	if _, err := log.Between(context.Background(), nil, day, day, 10); err == nil {
		t.Error("between with no kind has no error")
	}
}

func TestSetLinks(t *testing.T) {
	ctx := context.Background()
	db, log := open(t)
	emit(ctx, t, db, turn, event.Subject{ID: "t:1", Item: "X-2"})
	emit(ctx, t, db, note{kind: "epic.item_added"}, event.Subject{ID: "t:2", Item: "X-2", Parent: "X-7"})
	links := []event.Link{{Item: "x-2", Parent: "X-9"}, {Item: "x-2", Parent: "x-1"}, {Item: "X-3", Parent: "X-1"},
		{Item: "X-4"}, {Item: "X-5", Parent: "X-5"}, {Item: "no key", Parent: "X-1"}}
	rows, moved, err := log.SetLinks(ctx, links)
	if err != nil || rows != 1 || !moved {
		t.Fatalf("%d %v %v", rows, moved, err)
	}
	got := all(t, log)
	if got[0].Parent != "X-1" || got[1].Parent != "X-7" {
		t.Fatalf("parents %+v", got)
	}

	// The same links need no writer.
	err = db.Tx(ctx, func(*store.Tx) error {
		limit, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		rows, moved, err := log.SetLinks(limit, links)
		if rows != 0 || moved || err != nil {
			t.Errorf("same links: %d %v %v", rows, moved, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// A row that came with an old parent gets the parent of the link.
	emit(ctx, t, db, turn, event.Subject{ID: "t:3", Item: "X-2", Parent: "X-9"})
	rows, moved, err = log.SetLinks(ctx, links)
	if err != nil || rows != 1 || moved {
		t.Fatalf("stale row: %d %v %v", rows, moved, err)
	}

	parents, err := log.Parents(ctx, []string{"x-2", "X-3", "X-4", "X-8"})
	if err != nil || len(parents) != 2 || parents["X-2"] != "X-1" || parents["X-3"] != "X-1" {
		t.Fatalf("parents %v %v", parents, err)
	}
	children, err := log.Children(ctx, []string{"x-1", "X-8"})
	if err != nil || !slices.Equal(children, []string{"X-2", "X-3"}) {
		t.Fatalf("children %v %v", children, err)
	}

	rows, moved, err = log.SetLinks(ctx, []event.Link{{Item: "X-2"}})
	if err != nil || rows != 2 || !moved || all(t, log)[0].Parent != "" {
		t.Fatalf("clear: %d %v %v", rows, moved, err)
	}
}

func TestUplink(t *testing.T) {
	ctx := context.Background()
	db, log := open(t)
	emit(ctx, t, db, turn, event.Subject{ID: "t:1"}, event.Subject{ID: "t:copied", Copied: true},
		event.Subject{ID: "t:2"}, event.Subject{ID: "t:3"})
	check := func(limit int, want string, pending int) {
		t.Helper()
		rows, err := log.Uplink(ctx, limit)
		n, err2 := log.UplinkPending(ctx)
		if err != nil || err2 != nil || ids(rows) != want || n != pending {
			t.Fatalf("%q %d %v %v", ids(rows), n, err, err2)
		}
	}
	to := func(seq int64) {
		t.Helper()
		if err := log.UplinkTo(ctx, seq); err != nil {
			t.Fatal(err)
		}
	}
	check(10, "t:1 t:2 t:3", 3)
	check(2, "t:1 t:2", 3)
	to(3)
	check(10, "t:3", 1)
	to(0) // the home has its own rows
	check(10, "", 0)
	emit(ctx, t, db, turn, event.Subject{ID: "t:4"})
	check(10, "t:4", 1)
}

func TestStateChanges(t *testing.T) {
	ctx := context.Background()
	db, log := open(t)
	changed := note{kind: "item.state_changed", Text: "done"}
	emit(ctx, t, db, changed, event.Subject{ID: "t:1", Item: "X-1", At: day.Add(time.Hour)},
		event.Subject{ID: "t:2", Item: "X-1", At: day}, event.Subject{ID: "t:3", Item: "X-3", At: day})
	emit(ctx, t, db, turn, event.Subject{ID: "t:4", Item: "X-1", At: day.Add(2 * time.Hour)}, event.Subject{ID: "t:5", Item: "X-2", At: day})
	if _, err := log.Prune(ctx, day.Add(24*time.Hour)); err != nil { // the payloads go
		t.Fatal(err)
	}
	got, err := log.StateChanges(ctx, []string{"x-1", "X-2", "X-3"})
	want := map[string]time.Time{"X-1": day.Add(time.Hour), "X-3": day}
	if err != nil || !maps.EqualFunc(got, want, time.Time.Equal) {
		t.Fatalf("%v %v", got, err)
	}
}

func TestPrune(t *testing.T) {
	ctx := context.Background()
	db, log := open(t)
	old := []event.Subject{{ID: "t:private", At: day, Summary: "secret", Private: true}, {ID: "t:public", At: day, Summary: "kept"}}
	for i := range 1200 { // more than one batch
		old = append(old, event.Subject{ID: fmt.Sprintf("t:%d", i), At: day})
	}
	emit(ctx, t, db, note{kind: "turn.ended", Text: "x"}, old...)
	emit(ctx, t, db, note{kind: "turn.ended", Text: "x"}, event.Subject{ID: "t:new", At: day.Add(time.Hour), Summary: "new", Private: true})
	n, err := log.Prune(ctx, day.Add(time.Minute))
	if err != nil || n != 1202 {
		t.Fatalf("%d %v", n, err)
	}
	rows, err := log.Page(ctx, event.Query{Limit: 2})
	newest, err2 := log.Page(ctx, event.Query{Newest: true, Limit: 2})
	if err != nil || err2 != nil {
		t.Fatal(err, err2)
	}
	private, public, fresh, last := rows.Rows[0], rows.Rows[1], newest.Rows[0], newest.Rows[1]
	if private.Summary != "" || private.Payload != nil || public.Summary != "kept" || public.Payload != nil || last.Payload != nil {
		t.Fatalf("old: %+v %+v %+v", private, public, last)
	}
	if fresh.Summary != "new" || payloadOf(t, fresh) != `{"text":"x"}` {
		t.Fatalf("new: %+v", fresh)
	}
	if n, err := log.Prune(ctx, day.Add(time.Minute)); err != nil || n != 0 {
		t.Fatalf("second: %d %v", n, err)
	}
}

package events

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

// versionedCoster is a fakeCoster with a version. With gate set, the first call waits until gate closes.
type versionedCoster struct {
	fakeCoster
	version string
	entered chan struct{}
	gate    chan struct{}
}

func (v *versionedCoster) UsageVersion() string { return v.version }

func (v *versionedCoster) Cost(ctx context.Context, cells []UsageCell, groups int) (wire.UsageCost, []wire.UsageCost, error) {
	if v.gate != nil && v.calls == 0 {
		close(v.entered)
		<-v.gate
	}
	return v.fakeCoster.Cost(ctx, cells, groups)
}

func TestUsageReadsRunInParallel(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", t0, 10, 0, nil), qrow("b", t0, 5, 0, nil))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Two slow reads hold two connections of the pool. With one connection, the second read waits until the deadline.
	var held []*sql.Rows
	for range 2 {
		rows, err := s.telemetry.Read(ctx).QueryContext(ctx, "SELECT seq FROM usage")
		if err != nil {
			t.Fatalf("a read waits for the other read: %v", err)
		}
		held = append(held, rows)
	}
	defer func() {
		for _, r := range held {
			r.Close()
		}
	}()
	if p, err := s.Usage(ctx, wire.UsageQuery{By: []string{"model"}}, nil, nil); err != nil || p.Total.Tokens.Input != 15 {
		t.Fatalf("usage waits for the reads: %v %+v", err, p.Total)
	}
	if _, _, _, err := s.Spans(ctx, SpanFilter{Session: "s1"}); err != nil {
		t.Fatalf("spans wait for the reads: %v", err)
	}
	if _, err := s.AppendUsage(ctx, []wire.TokenUsage{qrow("c", t0, 1, 0, nil)}); err != nil {
		t.Fatalf("a write waits for the reads: %v", err)
	}
}

func TestUsageCacheGivesTheSameAnswer(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", t0, 10, 0, nil), qrow("b", t0, 5, 0, func(r *wire.TokenUsage) { r.Item = "OVERSIRE-1" }))
	c := &versionedCoster{version: "v1", entered: make(chan struct{}), gate: make(chan struct{})}
	q := wire.UsageQuery{By: []string{"item"}, Cost: true}
	type result struct {
		page wire.TokenUsagePage
		err  error
	}
	first := make(chan result, 1)
	go func() {
		p, err := s.Usage(context.Background(), q, nil, c)
		first <- result{p, err}
	}()
	<-c.entered
	// An equal read joins the read that runs: it runs no query of its own.
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Usage(gone, q, nil, c); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	close(c.gate)
	r := <-first
	if r.err != nil || r.page.Total.Tokens.Input != 15 {
		t.Fatalf("%v %+v", r.err, r.page)
	}
	again, err := s.Usage(context.Background(), q, nil, c)
	if err != nil || c.calls != 1 {
		t.Fatalf("calls %d err %v", c.calls, err)
	}
	if again.Total.Tokens != r.page.Total.Tokens || len(again.Groups) != len(r.page.Groups) {
		t.Errorf("again = %+v, first = %+v", again, r.page)
	}
	// A coster with no version keeps no answer.
	plain := &fakeCoster{}
	for range 2 {
		if _, err := s.Usage(context.Background(), q, nil, plain); err != nil {
			t.Fatal(err)
		}
	}
	if plain.calls != 2 {
		t.Errorf("plain calls = %d", plain.calls)
	}
}

func TestUsageCacheClearsOnNewRow(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	seed(t, s, qrow("a", t0, 10, 0, func(r *wire.TokenUsage) { r.Item = "OVERSIRE-2" }))
	c := &versionedCoster{version: "v1"}
	q := wire.UsageQuery{By: []string{"epic"}, Cost: true}
	check := func(what string, calls int, epic string) {
		t.Helper()
		p, err := s.Usage(ctx, q, nil, c)
		if err != nil || c.calls != calls {
			t.Fatalf("%s: calls %d, want %d, err %v", what, c.calls, calls, err)
		}
		if len(p.Groups) == 0 || p.Groups[0].Key["epic"] != epic {
			t.Errorf("%s: groups = %+v", what, p.Groups)
		}
	}
	check("first", 1, "")
	check("kept", 1, "")
	seed(t, s, qrow("b", t0, 1, 0, func(r *wire.TokenUsage) { r.Item = "OVERSIRE-2" }))
	check("new row", 2, "")
	seed(t, s, qrow("b", t0, 1, 0, func(r *wire.TokenUsage) { r.Item = "OVERSIRE-2" }))
	check("repeat row", 2, "")
	if _, err := s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-2", Parent: "OVERSIRE-1"}}); err != nil {
		t.Fatal(err)
	}
	check("new link", 3, "OVERSIRE-1")
	if _, err := s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-2", Parent: "OVERSIRE-1"}}); err != nil {
		t.Fatal(err)
	}
	check("same link", 3, "OVERSIRE-1")
	d := draft("plane:e1", "epic.item_added", "OVERSIRE-2")
	d.ParentItem = "OVERSIRE-9"
	if _, err := s.Append(ctx, []wire.EventDraft{d}); err != nil {
		t.Fatal(err)
	}
	check("epic row", 4, "OVERSIRE-9")
	if _, err := s.Append(ctx, []wire.EventDraft{draft("gh:x", "pr.opened", "OVERSIRE-2")}); err != nil {
		t.Fatal(err)
	}
	check("other row", 4, "OVERSIRE-9")
}

func TestUsageCacheClearsOnPriceChange(t *testing.T) {
	s := open(t)
	seed(t, s, qrow("a", t0, 10, 0, nil))
	c := &versionedCoster{version: "v1"}
	q := wire.UsageQuery{By: []string{"model"}, Cost: true}
	for _, v := range []string{"v1", "v1", "v2", "v2"} {
		c.version = v
		if _, err := s.Usage(context.Background(), q, nil, c); err != nil {
			t.Fatal(err)
		}
	}
	if c.calls != 2 {
		t.Errorf("calls = %d, want 2", c.calls)
	}
}

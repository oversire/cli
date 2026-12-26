package usage

import (
	"context"
	"strings"
	"testing"
	"time"
)

func srow(id string, from, to time.Duration) AgentSpan {
	return AgentSpan{ID: id, Start: storeT0.Add(from), End: storeT0.Add(to), Machine: "mbp", Harness: "claude", Session: "s1",
		Kind: SpanMachine, Sub: "test", Name: "go test", Source: SpanTranscript, Turn: 2, Item: "OVERSIRE-859"}
}

func spanIDs(spans []AgentSpan) string {
	ids := make([]string, len(spans))
	for i, s := range spans {
		ids[i] = s.ID
	}
	return strings.Join(ids, ",")
}

func TestAppendSpansDropsARepeat(t *testing.T) {
	s, ctx := open(t), context.Background()
	r := srow("claude:t1", 0, time.Second)
	r.Approx, r.Parent, r.Tie, r.OutputTokens = true, "claude:p", TieTask, 12
	rows, err := s.AppendSpans(ctx, []AgentSpan{r, r})
	if err != nil || len(rows) != 1 {
		t.Fatalf("%+v %v", rows, err)
	}
	if rows, err = s.AppendSpans(ctx, []AgentSpan{r}); err != nil || len(rows) != 0 {
		t.Fatalf("a repeat is new: %+v %v", rows, err)
	}
	page, _ := s.SpansTail(ctx, 0, 0)
	r.Project = "oversire"
	if len(page.Rows) != 1 || page.Rows[0] != r || page.More || page.Next != 1 {
		t.Fatalf("%+v", page)
	}
	if h, _ := s.SpansHead(ctx); h != 1 {
		t.Fatalf("head %d", h)
	}
}

func TestAppendSpansQueuesOnAMember(t *testing.T) {
	s, ctx := open(t), context.Background()
	queue := true
	s.QueueWhen(func() bool { return queue })
	var got []AgentSpan
	s.SubscribeSpans(func(rows []AgentSpan) { got = append(got, rows...) })
	addSpans(t, s, srow("claude:t1", 0, time.Second), srow("claude:t2", 0, time.Second))
	if n, _ := s.PendingSpans(ctx); n != 2 {
		t.Fatalf("pending %d", n)
	}
	queue = false
	addSpans(t, s, srow("claude:t3", 0, time.Second))
	if n, _ := s.PendingSpans(ctx); n != 2 {
		t.Fatalf("home queued a row: %d", n)
	}
	if len(got) != 3 {
		t.Fatalf("published %d", len(got))
	}
}

func TestAppendSpansFillsTheParent(t *testing.T) {
	s, ctx := open(t), context.Background()
	setLink(t, s, "OVERSIRE-859", "OVERSIRE-844")
	r := srow("claude:t1", 0, time.Second)
	r.Item = "oversire-859"
	rows, err := s.AppendSpans(ctx, []AgentSpan{r})
	if err != nil || len(rows) != 1 || rows[0].Item != "OVERSIRE-859" || rows[0].ParentItem != "OVERSIRE-844" || rows[0].Project != "oversire" {
		t.Fatalf("%+v %v", rows, err)
	}
}

func TestNormalizeSpanRefusesAnEndBeforeTheStart(t *testing.T) {
	bad := map[string]func(*AgentSpan){
		"end":     func(r *AgentSpan) { r.End = r.Start.Add(-time.Millisecond) },
		"id":      func(r *AgentSpan) { r.ID = "Claude:x" },
		"space":   func(r *AgentSpan) { r.ID = "claude:a b" },
		"machine": func(r *AgentSpan) { r.Machine = "" },
		"harness": func(r *AgentSpan) { r.Harness = "" },
		"session": func(r *AgentSpan) { r.Session = "" },
		"kind":    func(r *AgentSpan) { r.Kind = "" },
		"source":  func(r *AgentSpan) { r.Source = "" },
		"start":   func(r *AgentSpan) { r.Start = time.Time{} },
	}
	for name, f := range bad {
		r := srow("claude:t1", 0, time.Second)
		f(&r)
		if _, err := NormalizeSpan(r); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	s := open(t)
	if _, err := s.AppendSpans(context.Background(), []AgentSpan{srow("claude:ok", 0, 0), srow("bad", 0, 0)}); err == nil {
		t.Fatal("a bad row in the batch")
	}
	if p, _ := s.SpansTail(context.Background(), 0, 0); len(p.Rows) != 0 {
		t.Fatalf("a bad batch wrote %d rows", len(p.Rows))
	}
}

func TestNormalizeSpanClipsTheName(t *testing.T) {
	r := srow("claude:t1", 0, time.Second)
	r.Name = "git\n  push " + strings.Repeat("é", 100)
	r.Start, r.End = r.Start.Add(1500*time.Microsecond), r.End.Add(1500*time.Microsecond)
	g, err := NormalizeSpan(r)
	if err != nil {
		t.Fatal(err)
	}
	if n := []rune(g.Name); len(n) != 80 || !strings.HasPrefix(g.Name, "git push é") || !strings.HasSuffix(g.Name, "…") {
		t.Fatalf("%q", g.Name)
	}
	if g.Start.Nanosecond()%int(time.Millisecond) != 0 || g.Start.Location() != time.UTC {
		t.Fatalf("%v", g.Start)
	}
}

func TestSpansOverlapTheWindow(t *testing.T) {
	s, ctx := open(t), context.Background()
	addSpans(t, s,
		srow("claude:across", 0, 10*time.Second),
		srow("claude:before", 0, 5*time.Second),
		srow("claude:inside", 6*time.Second, 7*time.Second),
		srow("claude:after", 20*time.Second, 21*time.Second),
	)
	got, next, more, err := s.Spans(ctx, SpanFilter{Session: "s1", Since: storeT0.Add(5 * time.Second), Until: storeT0.Add(20 * time.Second)})
	if err != nil || spanIDs(got) != "claude:across,claude:inside" || next != 3 || more {
		t.Fatalf("%s %d %v %v", spanIDs(got), next, more, err)
	}
	if _, _, _, err := s.Spans(ctx, SpanFilter{}); err == nil {
		t.Fatal("no session and no item")
	}
	got, _, _, _ = s.Spans(ctx, SpanFilter{Items: []string{"oversire-859"}})
	if len(got) != 4 {
		t.Fatalf("by item: %s", spanIDs(got))
	}
}

func TestSpansPagesInStartOrder(t *testing.T) {
	s, ctx := open(t), context.Background()
	addSpans(t, s, srow("claude:c", 3*time.Second, 4*time.Second), srow("claude:a", 0, time.Second),
		srow("claude:b", time.Second, 2*time.Second))
	got, next, more, _ := s.Spans(ctx, SpanFilter{Session: "s1", Limit: 2})
	if spanIDs(got) != "claude:a,claude:c" || next != 2 || !more {
		t.Fatalf("%s %d %v", spanIDs(got), next, more)
	}
	got, next, more, _ = s.Spans(ctx, SpanFilter{Session: "s1", Limit: 2, After: next})
	if spanIDs(got) != "claude:b" || next != 3 || more {
		t.Fatalf("%s %d %v", spanIDs(got), next, more)
	}
}

func TestSpansAgentFilter(t *testing.T) {
	s, ctx := open(t), context.Background()
	main, a1, a2 := srow("claude:main", 0, time.Second), srow("claude:a1", time.Second, 2*time.Second), srow("claude:a2", 2*time.Second, 3*time.Second)
	a1.Subagent, a2.Subagent = "a1", "a2"
	other := srow("claude:other", 0, time.Second)
	other.Session = "s2"
	addSpans(t, s, main, a1, a2, other)
	for agent, want := range map[string]string{"": "claude:main,claude:a1,claude:a2", AgentMain: "claude:main", "a1": "claude:a1"} {
		got, _, _, err := s.Spans(ctx, SpanFilter{Session: "s1", Agent: agent})
		if err != nil || spanIDs(got) != want {
			t.Errorf("agent %q: %s %v", agent, spanIDs(got), err)
		}
	}
}

func TestSpansTree(t *testing.T) {
	s, ctx := open(t), context.Background()
	setLink(t, s, "OVERSIRE-859", "OVERSIRE-844")
	child, epic, other := srow("claude:child", 0, time.Second), srow("claude:epic", time.Second, 2*time.Second), srow("claude:other", 0, time.Second)
	epic.Item, other.Item = "OVERSIRE-844", "OVERSIRE-1"
	addSpans(t, s, child, epic, other)
	if got, _, _, _ := s.Spans(ctx, SpanFilter{Items: []string{"OVERSIRE-844"}, Tree: true}); spanIDs(got) != "claude:child,claude:epic" {
		t.Fatalf("tree %s", spanIDs(got))
	}
	if got, _, _, _ := s.Spans(ctx, SpanFilter{Items: []string{"OVERSIRE-844"}}); spanIDs(got) != "claude:epic" {
		t.Fatalf("no tree %s", spanIDs(got))
	}
}

func TestPruneClearsTheSpanName(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := storeT0.Add(100 * 24 * time.Hour)
	old := srow("claude:old", 9*24*time.Hour-time.Minute, 9*24*time.Hour-time.Second)
	fresh := srow("claude:new", 100*24*time.Hour-time.Hour, 100*24*time.Hour-time.Minute)
	addSpans(t, s, old, fresh)
	if _, err := s.Prune(ctx, now); err != nil {
		t.Fatal(err)
	}
	page, _ := s.SpansTail(ctx, 0, 0)
	if g := page.Rows[0]; g.Name != "" || !g.Start.Equal(old.Start) || !g.End.Equal(old.End) || g.Kind != old.Kind || g.Sub != old.Sub {
		t.Fatalf("%+v", g)
	}
	if g := page.Rows[1]; g.Name != "go test" {
		t.Fatalf("%+v", g)
	}
}

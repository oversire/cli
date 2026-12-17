package events

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

// untiedSpan is a span of session s1 with no item.
func untiedSpan(id string, from, to time.Duration) wire.AgentSpan {
	r := srow(id, from, to)
	r.Item = ""
	return r
}

func agentRow(id, kind, item, session string, at time.Time) wire.EventDraft {
	return wire.EventDraft{ID: id, At: at, Kind: kind, Item: item, ActorType: wire.ActorAgent, Actor: "claude " + session, Via: "cli",
		Summary: kind + " " + item}
}

func spanByID(t *testing.T, s *Store, id string) wire.AgentSpan {
	t.Helper()
	rows, _, _, err := s.Spans(context.Background(), SpanFilter{Session: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no span %s", id)
	return wire.AgentSpan{}
}

func usageByID(t *testing.T, s *Store, id string) wire.TokenUsage {
	t.Helper()
	page, err := s.UsageTail(context.Background(), 0, MaxLimit)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range page.Rows {
		if u.ID == id {
			return u
		}
	}
	t.Fatalf("no usage row %s", id)
	return wire.TokenUsage{}
}

func TestRetieUpdatesSpansAndUsage(t *testing.T) {
	s, ctx := open(t), context.Background()
	s.SetLinks(ctx, []wire.ItemLink{{Item: "OVERSIRE-900", Parent: "OVERSIRE-899"}})
	addSpans(t, s, untiedSpan("claude:m1", 0, time.Minute))
	u := urow("claude:m1", t0.Add(30*time.Second))
	free := urow("visor:x1", t0.Add(20*time.Second)) // no span of its own: the span that holds it gives the item
	if _, err := s.AppendUsage(ctx, []wire.TokenUsage{u, free}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(ctx, []wire.EventDraft{agentRow("t:1", "item.created", "OVERSIRE-900", "s1", t0.Add(3*time.Hour))}); err != nil {
		t.Fatal(err)
	}
	res, err := s.Retie(ctx, []string{"s1"})
	if err != nil || res != (RetieResult{Sessions: 1, Spans: 1, Usage: 2}) {
		t.Fatalf("%+v %v", res, err)
	}
	sp := spanByID(t, s, "claude:m1")
	if sp.Item != "OVERSIRE-900" || sp.ParentItem != "OVERSIRE-899" || sp.Project != "oversire" || sp.Tie != wire.TieCreated {
		t.Fatalf("%+v", sp)
	}
	for _, id := range []string{"claude:m1", "visor:x1"} {
		if got := usageByID(t, s, id); got.Item != "OVERSIRE-900" || got.ParentItem != "OVERSIRE-899" || got.Project != "oversire" ||
			got.Tie != wire.TieCreated {
			t.Fatalf("%+v", got)
		}
	}
	if res, _ := s.Retie(ctx, []string{"s1"}); res != (RetieResult{}) {
		t.Fatalf("a second pass changed rows: %+v", res)
	}
}

func TestRetieNeverChangesExactTies(t *testing.T) {
	s, ctx := open(t), context.Background()
	exact := srow("claude:m1", 0, time.Minute)
	exact.Tie = wire.TieTask
	addSpans(t, s, exact)
	u := urow("claude:m1", t0)
	u.Item, u.Tie = "OVERSIRE-859", wire.TieTask
	old := urow("claude:m2", t0) // a row of an older daemon: an item and no tie
	old.Item = "OVERSIRE-1"
	s.AppendUsage(ctx, []wire.TokenUsage{u, old})
	s.Append(ctx, []wire.EventDraft{agentRow("t:1", "item.created", "OVERSIRE-900", "s1", t0.Add(time.Minute))})
	if res, err := s.Retie(ctx, []string{"s1"}); err != nil || res != (RetieResult{}) {
		t.Fatalf("%+v %v", res, err)
	}
	if sp := spanByID(t, s, "claude:m1"); sp.Item != "OVERSIRE-859" || sp.Tie != wire.TieTask {
		t.Fatalf("%+v", sp)
	}
	if got := usageByID(t, s, "claude:m2"); got.Item != "OVERSIRE-1" {
		t.Fatalf("%+v", got)
	}
}

func TestRetieMakesUsageAnswersOld(t *testing.T) {
	s, ctx := open(t), context.Background()
	addSpans(t, s, untiedSpan("claude:m1", 0, time.Minute))
	s.AppendUsage(ctx, []wire.TokenUsage{urow("claude:m1", t0)})
	gen := s.usageGen.Load()
	if _, err := s.Retie(ctx, []string{"s1"}); err != nil || s.usageGen.Load() != gen {
		t.Fatalf("no change made the answers old: %v", err)
	}
	s.Append(ctx, []wire.EventDraft{agentRow("t:1", "comment.created", "OVERSIRE-900", "s1", t0.Add(time.Minute))})
	gen = s.usageGen.Load()
	if res, err := s.Retie(ctx, []string{"s1"}); err != nil || res.Usage != 1 || s.usageGen.Load() == gen {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestRetieDoesNotQueueTheOutbox(t *testing.T) {
	s, ctx := open(t), context.Background()
	addSpans(t, s, untiedSpan("claude:m1", 0, time.Minute))
	s.AppendUsage(ctx, []wire.TokenUsage{urow("claude:m1", t0)})
	s.Append(ctx, []wire.EventDraft{agentRow("t:1", "comment.created", "OVERSIRE-900", "s1", t0.Add(time.Minute))})
	s.QueueWhen(func() bool { return true })
	if res, err := s.Retie(ctx, []string{"s1"}); err != nil || res.Spans != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	n, _ := s.PendingSpans(ctx)
	m, _ := s.PendingUsage(ctx)
	if n != 0 || m != 0 {
		t.Fatalf("pending %d spans, %d usage", n, m)
	}
}

func TestRetieSkipsOldSessions(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "events.db"), func() time.Time { return t0.Add(Keep + time.Hour) })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	addSpans(t, s, untiedSpan("claude:m1", 0, time.Minute))
	s.Append(ctx, []wire.EventDraft{agentRow("t:1", "comment.created", "OVERSIRE-900", "s1", t0.Add(time.Minute))})
	if res, err := s.RetieAll(ctx); err != nil || res != (RetieResult{}) {
		t.Fatalf("%+v %v", res, err)
	}
	if sp := spanByID(t, s, "claude:m1"); sp.Item != "" {
		t.Fatalf("%+v", sp)
	}
}

// runRetier runs r until cond is true or 5 s pass, then stops it.
func runRetier(t *testing.T, r *Retier, cond func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRetierRunsAFullPassOnce(t *testing.T) {
	s, ctx := open(t), context.Background()
	state := filepath.Join(t.TempDir(), "retie.json")
	addSpans(t, s, untiedSpan("claude:m1", 0, time.Minute))
	s.Append(ctx, []wire.EventDraft{agentRow("t:1", "comment.created", "OVERSIRE-900", "s1", t0.Add(time.Minute))})
	home := func() bool { return false }
	runRetier(t, NewRetier(s, home, state, nil), func() bool { _, err := os.Stat(state); return err == nil })
	if sp := spanByID(t, s, "claude:m1"); sp.Item != "OVERSIRE-900" || sp.Tie != wire.TieAction {
		t.Fatalf("%+v", sp)
	}
	b, _ := os.ReadFile(state)
	if string(b) != `{"rules":1}` {
		t.Fatalf("%s", b)
	}
	// New rows with no touch: a second Run with the same state runs no full pass.
	addSpans(t, s, untiedSpan("claude:m2", 2*time.Hour, 2*time.Hour+time.Minute))
	s.Append(ctx, []wire.EventDraft{agentRow("t:2", "comment.created", "OVERSIRE-901", "s1", t0.Add(2*time.Hour))})
	stop := time.Now().Add(100 * time.Millisecond)
	runRetier(t, NewRetier(s, home, state, nil), func() bool { return time.Now().After(stop) })
	if sp := spanByID(t, s, "claude:m2"); sp.Item != "" {
		t.Fatalf("a second full pass: %+v", sp)
	}
}

func TestRetierRunsThePhasePassOnce(t *testing.T) {
	s, ctx := open(t), context.Background()
	state := filepath.Join(t.TempDir(), "retie.json")
	os.WriteFile(state, []byte(`{"rules":2,"phases":1}`), 0o600)
	s.AppendUsage(ctx, []wire.TokenUsage{
		subUsage("claude:u1", "s1", "a1", "general-purpose", "Plan X-1", "plan", wire.UsageWork),
	})
	r := NewRetier(s, func() bool { return false }, state, nil).WithPhases(2, phaseTestFunc)
	r.wait, r.most = time.Millisecond, 10*time.Millisecond
	runRetier(t, r, func() bool { return usageByID(t, s, "claude:u1").Phase == wire.UsagePlan })
	b, _ := os.ReadFile(state)
	if string(b) != `{"rules":2,"phases":2}` {
		t.Fatalf("state %s", b)
	}
	// A second start with the same state runs no phase pass.
	s.AppendUsage(ctx, []wire.TokenUsage{
		subUsage("claude:u2", "s1", "a2", "general-purpose", "Plan X-2", "plan", wire.UsageWork),
	})
	stop := time.Now().Add(100 * time.Millisecond)
	runRetier(t, NewRetier(s, func() bool { return false }, state, nil).WithPhases(2, phaseTestFunc),
		func() bool { return time.Now().After(stop) })
	if got := usageByID(t, s, "claude:u2"); got.Phase != wire.UsageWork {
		t.Fatalf("a second phase pass: %+v", got)
	}
	// A member does not run the phase pass.
	os.WriteFile(state, []byte(`{"rules":2,"phases":1}`), 0o600)
	member := NewRetier(s, func() bool { return true }, state, nil).WithPhases(2, phaseTestFunc)
	member.wait, member.most = time.Millisecond, 10*time.Millisecond
	runRetier(t, member, func() bool { return false })
	if got := usageByID(t, s, "claude:u2"); got.Phase != wire.UsageWork {
		t.Fatalf("a member ran the phase pass: %+v", got)
	}
}

func TestRetierTouchesSessionsOfNewRows(t *testing.T) {
	s, ctx := open(t), context.Background()
	r := NewRetier(s, func() bool { return false }, filepath.Join(t.TempDir(), "retie.json"), nil)
	addSpans(t, s, untiedSpan("claude:m1", 0, time.Minute))
	u := urow("claude:u1", t0)
	u.Session = "s2"
	s.AppendUsage(ctx, []wire.TokenUsage{u})
	tied := wire.EventDraft{ID: "t:2", At: t0, Kind: "item.time_tied", Item: "OVERSIRE-1", ActorType: wire.ActorHuman, Actor: "fritz",
		Via: "cli", Summary: "tie", Payload: json.RawMessage(`{"session":"s4","spans":1,"usage":0}`)}
	s.Append(ctx, []wire.EventDraft{agentRow("t:1", "item.updated", "OVERSIRE-1", "s3", t0), tied,
		agentRow("t:3", "turn.ended", "", "s5", t0)})
	got := r.take()
	slices.Sort(got)
	if !slices.Equal(got, []string{"s1", "s2", "s3", "s4"}) {
		t.Fatalf("%v", got)
	}
}

func TestRetierSkipsOnAMember(t *testing.T) {
	s, ctx := open(t), context.Background()
	state := filepath.Join(t.TempDir(), "retie.json")
	r := NewRetier(s, func() bool { return true }, state, nil)
	r.wait, r.most = time.Millisecond, 10*time.Millisecond
	addSpans(t, s, untiedSpan("claude:m1", 0, time.Minute))
	s.Append(ctx, []wire.EventDraft{agentRow("t:1", "comment.created", "OVERSIRE-900", "s1", t0.Add(time.Minute))})
	runRetier(t, r, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.touched) == 0
	})
	if sp := spanByID(t, s, "claude:m1"); sp.Item != "" {
		t.Fatalf("%+v", sp)
	}
	if _, err := os.Stat(state); err == nil {
		t.Fatal("a member ran the full pass")
	}
}

func TestRetierTiesTheTouchedSessions(t *testing.T) {
	s, ctx := open(t), context.Background()
	state := filepath.Join(t.TempDir(), "retie.json")
	os.WriteFile(state, []byte(`{"rules":1}`), 0o600)
	r := NewRetier(s, func() bool { return false }, state, nil)
	r.wait, r.most = time.Millisecond, 10*time.Millisecond
	addSpans(t, s, untiedSpan("claude:m1", 0, time.Minute))
	s.Append(ctx, []wire.EventDraft{agentRow("t:1", "comment.created", "OVERSIRE-900", "s1", t0.Add(time.Minute))})
	runRetier(t, r, func() bool { return spanByID(t, s, "claude:m1").Item != "" })
	if sp := spanByID(t, s, "claude:m1"); sp.Item != "OVERSIRE-900" {
		t.Fatalf("%+v", sp)
	}
}

func TestActorSession(t *testing.T) {
	for actor, want := range map[string]string{"claude 24aa1807-46b3": "24aa1807-46b3", "claude": "", "claude/claude-opus-5-5": "",
		"agent": "", "claude/x y": "", "claude ": ""} {
		_, got, ok := ActorSession(actor)
		if got != want || ok != (want != "") {
			t.Errorf("%q: %q %v", actor, got, ok)
		}
	}
}

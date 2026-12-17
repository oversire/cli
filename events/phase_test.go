package events

import (
	"context"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

func phaseTestFunc(agentType, task, role string) wire.UsagePhase {
	if len(task) >= 4 && task[:4] == "Plan" {
		return wire.UsagePlan
	}
	if len(task) >= 9 && task[:9] == "Implement" {
		return wire.UsageWork
	}
	return wire.UsageOther
}

func subUsage(id, session, sub, agentType, task, role string, phase wire.UsagePhase) wire.TokenUsage {
	u := urow(id, t0)
	u.Session, u.Subagent, u.SubagentType, u.SubagentTask, u.Role, u.Phase = session, sub, agentType, task, role, phase
	u.Item, u.Tie = "OVERSIRE-859", wire.TieTask
	return u
}

func subSpan(id, session, sub string, phase wire.UsagePhase) wire.AgentSpan {
	sp := srow(id, 0, time.Minute)
	sp.Session, sp.Subagent, sp.Phase = session, sub, phase
	sp.Item, sp.Tie = "OVERSIRE-859", wire.TieTask
	return sp
}

func TestRephaseUpdatesSubagentRows(t *testing.T) {
	s, ctx := open(t), context.Background()
	s.AppendUsage(ctx, []wire.TokenUsage{
		subUsage("claude:u1", "s1", "a1", "general-purpose", "Plan CAR-18 app shell", "plan", wire.UsageWork),
		subUsage("claude:u2", "s1", "a1", "general-purpose", "Plan CAR-18 app shell", "plan", wire.UsageWork),
	})
	addSpans(t, s, subSpan("claude:m1", "s1", "a1", wire.UsageWork))
	res, err := s.Rephase(ctx, phaseTestFunc)
	if err != nil || res != (RephaseResult{Subagents: 1, Usage: 2, Spans: 1}) {
		t.Fatalf("%+v %v", res, err)
	}
	for _, id := range []string{"claude:u1", "claude:u2"} {
		if got := usageByID(t, s, id); got.Phase != wire.UsagePlan {
			t.Fatalf("%s: %+v", id, got)
		}
	}
	if sp := spanByID(t, s, "claude:m1"); sp.Phase != wire.UsagePlan {
		t.Fatalf("%+v", sp)
	}
	if res, err := s.Rephase(ctx, phaseTestFunc); err != nil || res != (RephaseResult{}) {
		t.Fatalf("a second pass changed rows: %+v %v", res, err)
	}
}

func TestRephaseKeepsMainRowsAndTies(t *testing.T) {
	s, ctx := open(t), context.Background()
	main := urow("claude:u1", t0)
	main.Item, main.Tie, main.Phase = "OVERSIRE-1", wire.TieLedger, wire.UsageReview
	sub := subUsage("claude:u2", "s1", "a1", "general-purpose", "Plan X-1", "plan", wire.UsageWork)
	s.AppendUsage(ctx, []wire.TokenUsage{main, sub})
	mainSpan := srow("claude:m1", 0, time.Minute)
	mainSpan.Item, mainSpan.Tie, mainSpan.Phase = "OVERSIRE-1", wire.TieLedger, wire.UsageReview
	addSpans(t, s, mainSpan, subSpan("claude:m2", "s1", "a1", wire.UsageWork))
	if _, err := s.Rephase(ctx, phaseTestFunc); err != nil {
		t.Fatal(err)
	}
	if got := usageByID(t, s, "claude:u1"); got.Phase != wire.UsageReview || got.Item != "OVERSIRE-1" || got.Tie != wire.TieLedger {
		t.Fatalf("main row changed: %+v", got)
	}
	if got := usageByID(t, s, "claude:u2"); got.Phase != wire.UsagePlan || got.Item != "OVERSIRE-859" || got.Tie != wire.TieTask {
		t.Fatalf("tie changed: %+v", got)
	}
	if sp := spanByID(t, s, "claude:m1"); sp.Phase != wire.UsageReview || sp.Item != "OVERSIRE-1" || sp.Tie != wire.TieLedger {
		t.Fatalf("main span changed: %+v", sp)
	}
	if sp := spanByID(t, s, "claude:m2"); sp.Phase != wire.UsagePlan || sp.Item != "OVERSIRE-859" || sp.Tie != wire.TieTask {
		t.Fatalf("span tie changed: %+v", sp)
	}
}

func TestRephaseSkipsSpansWhenGroupsDiffer(t *testing.T) {
	s, ctx := open(t), context.Background()
	s.AppendUsage(ctx, []wire.TokenUsage{
		subUsage("claude:u1", "s1", "a1", "general-purpose", "Plan X-1", "plan", wire.UsageOther),
		subUsage("claude:u2", "s1", "a1", "general-purpose", "Implement X-2", "work", wire.UsageOther),
	})
	addSpans(t, s, subSpan("claude:m1", "s1", "a1", wire.UsageOther))
	if _, err := s.Rephase(ctx, phaseTestFunc); err != nil {
		t.Fatal(err)
	}
	if got := usageByID(t, s, "claude:u1"); got.Phase != wire.UsagePlan {
		t.Fatalf("%+v", got)
	}
	if got := usageByID(t, s, "claude:u2"); got.Phase != wire.UsageWork {
		t.Fatalf("%+v", got)
	}
	if sp := spanByID(t, s, "claude:m1"); sp.Phase != wire.UsageOther {
		t.Fatalf("span changed: %+v", sp)
	}
}

func TestRephaseMakesUsageAnswersOld(t *testing.T) {
	s, ctx := open(t), context.Background()
	s.AppendUsage(ctx, []wire.TokenUsage{
		subUsage("claude:u1", "s1", "a1", "general-purpose", "Plan X-1", "plan", wire.UsageWork),
	})
	q := wire.UsageQuery{By: []string{"phase"}, Scope: "subagent"}
	page, err := s.Usage(ctx, q, nil, nil)
	if err != nil || len(page.Groups) != 1 || page.Groups[0].Key["phase"] != string(wire.UsageWork) {
		t.Fatalf("%+v %v", page, err)
	}
	gen := s.usageGen.Load()
	res, err := s.Rephase(ctx, phaseTestFunc)
	if err != nil || res.Usage != 1 || s.usageGen.Load() == gen {
		t.Fatalf("%+v %v", res, err)
	}
	page, err = s.Usage(ctx, q, nil, nil)
	if err != nil || len(page.Groups) != 1 || page.Groups[0].Key["phase"] != string(wire.UsagePlan) {
		t.Fatalf("%+v %v", page, err)
	}
}

func TestRephaseDoesNotQueueTheOutbox(t *testing.T) {
	s, ctx := open(t), context.Background()
	s.QueueWhen(func() bool { return true })
	s.AppendUsage(ctx, []wire.TokenUsage{
		subUsage("claude:u1", "s1", "a1", "general-purpose", "Plan X-1", "plan", wire.UsageWork),
	})
	addSpans(t, s, subSpan("claude:m1", "s1", "a1", wire.UsageWork))
	n0, _ := s.PendingUsage(ctx)
	m0, _ := s.PendingSpans(ctx)
	res, err := s.Rephase(ctx, phaseTestFunc)
	if err != nil || res.Usage != 1 || res.Spans != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	n, _ := s.PendingUsage(ctx)
	m, _ := s.PendingSpans(ctx)
	if n != n0 || m != m0 {
		t.Fatalf("pending %d -> %d usage, %d -> %d spans", n0, n, m0, m)
	}
}

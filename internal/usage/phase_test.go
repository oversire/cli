package usage

import (
	"context"
	"testing"
	"time"
)

func phaseTestFunc(agentType, task, role string) UsagePhase {
	if len(task) >= 4 && task[:4] == "Plan" {
		return UsagePlan
	}
	if len(task) >= 9 && task[:9] == "Implement" {
		return UsageWork
	}
	return UsageOther
}

func subUsage(id, session, sub, agentType, task, role string, phase UsagePhase) TokenUsage {
	u := urow(id, storeT0)
	u.Session, u.Subagent, u.SubagentType, u.SubagentTask, u.Role, u.Phase = session, sub, agentType, task, role, phase
	u.Item, u.Tie = "OVERSIRE-859", TieTask
	return u
}

func subSpan(id, session, sub string, phase UsagePhase) AgentSpan {
	sp := srow(id, 0, time.Minute)
	sp.Session, sp.Subagent, sp.Phase = session, sub, phase
	sp.Item, sp.Tie = "OVERSIRE-859", TieTask
	return sp
}

func TestRephaseUpdatesSubagentRows(t *testing.T) {
	s, ctx := open(t), context.Background()
	seed(t, s,
		subUsage("claude:u1", "s1", "a1", "general-purpose", "Plan CAR-18 app shell", "plan", UsageWork),
		subUsage("claude:u2", "s1", "a1", "general-purpose", "Plan CAR-18 app shell", "plan", UsageWork),
	)
	addSpans(t, s, subSpan("claude:m1", "s1", "a1", UsageWork))
	res, err := s.Rephase(ctx, phaseTestFunc)
	if err != nil || res != (RephaseResult{Subagents: 1, Usage: 2, Spans: 1}) {
		t.Fatalf("%+v %v", res, err)
	}
	for _, id := range []string{"claude:u1", "claude:u2"} {
		if got := usageByID(t, s, id); got.Phase != UsagePlan {
			t.Fatalf("%s: %+v", id, got)
		}
	}
	if sp := spanByID(t, s, "claude:m1"); sp.Phase != UsagePlan {
		t.Fatalf("%+v", sp)
	}
	if res, err := s.Rephase(ctx, phaseTestFunc); err != nil || res != (RephaseResult{}) {
		t.Fatalf("a second pass changed rows: %+v %v", res, err)
	}
}

func TestRephaseKeepsMainRowsAndTies(t *testing.T) {
	s, ctx := open(t), context.Background()
	main := urow("claude:u1", storeT0)
	main.Item, main.Tie, main.Phase = "OVERSIRE-1", TieLedger, UsageReview
	sub := subUsage("claude:u2", "s1", "a1", "general-purpose", "Plan X-1", "plan", UsageWork)
	seed(t, s, main, sub)
	mainSpan := srow("claude:m1", 0, time.Minute)
	mainSpan.Item, mainSpan.Tie, mainSpan.Phase = "OVERSIRE-1", TieLedger, UsageReview
	addSpans(t, s, mainSpan, subSpan("claude:m2", "s1", "a1", UsageWork))
	if _, err := s.Rephase(ctx, phaseTestFunc); err != nil {
		t.Fatal(err)
	}
	if got := usageByID(t, s, "claude:u1"); got.Phase != UsageReview || got.Item != "OVERSIRE-1" || got.Tie != TieLedger {
		t.Fatalf("main row changed: %+v", got)
	}
	if got := usageByID(t, s, "claude:u2"); got.Phase != UsagePlan || got.Item != "OVERSIRE-859" || got.Tie != TieTask {
		t.Fatalf("tie changed: %+v", got)
	}
	if sp := spanByID(t, s, "claude:m1"); sp.Phase != UsageReview || sp.Item != "OVERSIRE-1" || sp.Tie != TieLedger {
		t.Fatalf("main span changed: %+v", sp)
	}
	if sp := spanByID(t, s, "claude:m2"); sp.Phase != UsagePlan || sp.Item != "OVERSIRE-859" || sp.Tie != TieTask {
		t.Fatalf("span tie changed: %+v", sp)
	}
}

func TestRephaseSkipsSpansWhenGroupsDiffer(t *testing.T) {
	s, ctx := open(t), context.Background()
	seed(t, s,
		subUsage("claude:u1", "s1", "a1", "general-purpose", "Plan X-1", "plan", UsageOther),
		subUsage("claude:u2", "s1", "a1", "general-purpose", "Implement X-2", "work", UsageOther),
	)
	addSpans(t, s, subSpan("claude:m1", "s1", "a1", UsageOther))
	if _, err := s.Rephase(ctx, phaseTestFunc); err != nil {
		t.Fatal(err)
	}
	if got := usageByID(t, s, "claude:u1"); got.Phase != UsagePlan {
		t.Fatalf("%+v", got)
	}
	if got := usageByID(t, s, "claude:u2"); got.Phase != UsageWork {
		t.Fatalf("%+v", got)
	}
	if sp := spanByID(t, s, "claude:m1"); sp.Phase != UsageOther {
		t.Fatalf("span changed: %+v", sp)
	}
}

func TestRephaseMakesUsageAnswersOld(t *testing.T) {
	s, ctx := open(t), context.Background()
	seed(t, s,
		subUsage("claude:u1", "s1", "a1", "general-purpose", "Plan X-1", "plan", UsageWork),
	)
	q := UsageQuery{By: []string{"phase"}, Scope: "subagent"}
	page, err := s.Usage(ctx, q, nil, nil)
	if err != nil || len(page.Groups) != 1 || page.Groups[0].Key["phase"] != string(UsageWork) {
		t.Fatalf("%+v %v", page, err)
	}
	gen := s.usageGen.Load()
	res, err := s.Rephase(ctx, phaseTestFunc)
	if err != nil || res.Usage != 1 || s.usageGen.Load() == gen {
		t.Fatalf("%+v %v", res, err)
	}
	page, err = s.Usage(ctx, q, nil, nil)
	if err != nil || len(page.Groups) != 1 || page.Groups[0].Key["phase"] != string(UsagePlan) {
		t.Fatalf("%+v %v", page, err)
	}
}

func TestRephaseDoesNotQueueTheOutbox(t *testing.T) {
	s, ctx := open(t), context.Background()
	s.QueueWhen(func() bool { return true })
	seed(t, s,
		subUsage("claude:u1", "s1", "a1", "general-purpose", "Plan X-1", "plan", UsageWork),
	)
	addSpans(t, s, subSpan("claude:m1", "s1", "a1", UsageWork))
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

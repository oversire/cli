package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

func TestAgentSession(t *testing.T) {
	in := session.DaemonSession{ID: "s1", Key: "k", Runtime: "orca", Harness: "claude", Profile: "p", Account: "a",
		DefinedAccount: "claude:btd", Model: "opus", LastMessage: "done"}
	resets := time.Date(2026, 12, 20, 17, 44, 3, 0, time.UTC)
	for _, c := range []struct {
		phase  session.SessionPhase
		reason session.SessionReason
		limit  *session.SessionLimit
		closed bool
		turn   agent.Turn
		resets *time.Time
	}{
		{phase: session.PhaseWorking},
		{phase: session.PhaseDone, closed: true, turn: agent.TurnEnded},
		{phase: session.PhaseFailed, closed: true, turn: agent.TurnFailed},
		{phase: session.PhaseWaiting},
		{phase: session.PhaseWaiting, reason: session.ReasonTurnEnd, turn: agent.TurnEnded},
		{phase: session.PhaseWaiting, reason: session.ReasonPermission, turn: agent.TurnBlocked},
		{phase: session.PhaseWaiting, reason: session.ReasonQuestion, turn: agent.TurnBlocked},
		{phase: session.PhaseLimited, turn: agent.TurnLimited},
		{phase: session.PhaseLimited, limit: &session.SessionLimit{ResetsAt: &resets}, turn: agent.TurnLimited, resets: &resets},
	} {
		in.State, in.Reason, in.Limit = c.phase, c.reason, c.limit
		want := agent.Session{ID: "s1", Key: "k", Runtime: "orca", Harness: "claude", Profile: "p", Account: "a",
			DefinedAccount: "claude:btd", Model: "opus", LastMessage: "done", Closed: c.closed, Turn: c.turn, ResetsAt: c.resets}
		if got := agentSession(in); !reflect.DeepEqual(got, want) {
			t.Errorf("%s %s: %+v, want %+v", c.phase, c.reason, got, want)
		}
	}
}

// startSpy records the orders of a test session.
type startSpy struct {
	noRuntime
	orders   []runtime.Order
	launched session.LaunchRequest
	stopped  session.SessionRef
}

func (s *startSpy) Launch(_ context.Context, rt string, o runtime.Order, r session.LaunchRequest) (runtime.Started, error) {
	s.orders, s.launched = append(s.orders, o), r
	return runtime.Started{Session: session.SessionRef{ID: rt + "-t1"}, PaneKey: "p1"}, nil
}

func (s *startSpy) Stop(_ context.Context, _ string, o runtime.Order, ref session.SessionRef) error {
	s.orders, s.stopped = append(s.orders, o), ref
	return nil
}

func TestAgentStarter(t *testing.T) {
	spy := &startSpy{}
	refs := map[string]agent.AgentSecretRef{"TOKEN": {Agent: "glm", Scope: agent.AgentSecretShared}}
	st, err := agentStarter{spy, spy}.Start(context.Background(), agents.Trial{Dir: "/d", Name: "test-glm", Title: "test · glm", Key: "test:glm",
		CLI: "claude", Model: "m", Effort: "high", Profile: "glm", Account: "claude:zai", Mode: "plan", Prompt: "Say OK.",
		Env: map[string]string{"A": "1"}, Secrets: refs})
	if err != nil || st.ID != "p1" || st.Reused || st.Stop(context.Background()) != nil {
		t.Fatalf("started = %+v, %v", st, err)
	}
	want := session.LaunchRequest{Repo: "/d", InPlace: true, Name: "test-glm", Title: "test · glm", Key: "test:glm", Agent: "claude", Model: "m",
		Effort: "high", Profile: "glm", DefinedAccount: "claude:zai", Mode: "plan", Prompt: "Say OK.", Env: map[string]string{"A": "1"}, EnvSecrets: refs}
	if !reflect.DeepEqual(spy.launched, want) || spy.stopped.ID != agent.RuntimeOversire+"-t1" {
		t.Fatalf("launched = %+v, stopped = %+v", spy.launched, spy.stopped)
	}
	for i, prefix := range []string{"agent-test-start-", "agent-test-stop-"} {
		o := spy.orders[i]
		if left := time.Until(o.ExpiresAt); !strings.HasPrefix(o.ID, prefix) || left < time.Minute || left > 2*time.Minute {
			t.Errorf("order %d = %+v", i, o)
		}
	}
}

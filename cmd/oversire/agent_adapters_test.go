package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/wire"
)

func TestAgentSession(t *testing.T) {
	in := wire.DaemonSession{ID: "s1", Key: "k", Runtime: "orca", Harness: "claude", Profile: "p", Account: "a",
		DefinedAccount: "claude:btd", Model: "opus", LastMessage: "done"}
	resets := time.Date(2026, 12, 20, 17, 44, 3, 0, time.UTC)
	for _, c := range []struct {
		phase  wire.SessionPhase
		reason wire.SessionReason
		limit  *wire.SessionLimit
		closed bool
		turn   agent.Turn
		resets *time.Time
	}{
		{phase: wire.PhaseWorking},
		{phase: wire.PhaseDone, closed: true, turn: agent.TurnEnded},
		{phase: wire.PhaseFailed, closed: true, turn: agent.TurnFailed},
		{phase: wire.PhaseWaiting},
		{phase: wire.PhaseWaiting, reason: wire.ReasonTurnEnd, turn: agent.TurnEnded},
		{phase: wire.PhaseWaiting, reason: wire.ReasonPermission, turn: agent.TurnBlocked},
		{phase: wire.PhaseWaiting, reason: wire.ReasonQuestion, turn: agent.TurnBlocked},
		{phase: wire.PhaseLimited, turn: agent.TurnLimited},
		{phase: wire.PhaseLimited, limit: &wire.SessionLimit{ResetsAt: &resets}, turn: agent.TurnLimited, resets: &resets},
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
	launched wire.LaunchRequest
	stopped  wire.SessionRef
}

func (s *startSpy) Launch(_ context.Context, rt string, o runtime.Order, r wire.LaunchRequest) (runtime.Started, error) {
	s.orders, s.launched = append(s.orders, o), r
	return runtime.Started{Session: wire.SessionRef{ID: rt + "-t1"}, PaneKey: "p1"}, nil
}

func (s *startSpy) Stop(_ context.Context, _ string, o runtime.Order, ref wire.SessionRef) error {
	s.orders, s.stopped = append(s.orders, o), ref
	return nil
}

func TestAgentStarter(t *testing.T) {
	spy := &startSpy{}
	refs := map[string]wire.AgentSecretRef{"TOKEN": {Agent: "glm", Scope: wire.AgentSecretShared}}
	st, err := agentStarter{spy, spy}.Start(context.Background(), agents.Trial{Dir: "/d", Name: "test-glm", Title: "test · glm", Key: "test:glm",
		CLI: "claude", Model: "m", Effort: "high", Profile: "glm", Account: "claude:zai", Mode: "plan", Prompt: "Say OK.",
		Env: map[string]string{"A": "1"}, Secrets: refs})
	if err != nil || st.ID != "p1" || st.Reused || st.Stop(context.Background()) != nil {
		t.Fatalf("started = %+v, %v", st, err)
	}
	want := wire.LaunchRequest{Repo: "/d", InPlace: true, Name: "test-glm", Title: "test · glm", Key: "test:glm", Agent: "claude", Model: "m",
		Effort: "high", Profile: "glm", DefinedAccount: "claude:zai", Mode: "plan", Prompt: "Say OK.", Env: map[string]string{"A": "1"}, EnvSecrets: refs}
	if !reflect.DeepEqual(spy.launched, want) || spy.stopped.ID != wire.RuntimeOversire+"-t1" {
		t.Fatalf("launched = %+v, stopped = %+v", spy.launched, spy.stopped)
	}
	for i, prefix := range []string{"agent-test-start-", "agent-test-stop-"} {
		o := spy.orders[i]
		if left := time.Until(o.ExpiresAt); !strings.HasPrefix(o.ID, prefix) || left < time.Minute || left > 2*time.Minute {
			t.Errorf("order %d = %+v", i, o)
		}
	}
}

package main

import (
	"reflect"
	"testing"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/wire"
)

func TestAgentSession(t *testing.T) {
	in := wire.DaemonSession{ID: "s1", Key: "k", Runtime: "orca", Harness: "claude", Profile: "p", Account: "a",
		DefinedAccount: "claude:btd", Model: "opus", LastMessage: "done"}
	want := agent.Session{ID: "s1", Key: "k", Runtime: "orca", Harness: "claude", Profile: "p", Account: "a",
		DefinedAccount: "claude:btd", Model: "opus", LastMessage: "done"}
	for phase, closed := range map[wire.SessionPhase]bool{wire.PhaseWorking: false, wire.PhaseDone: true, wire.PhaseFailed: true} {
		in.State, want.Closed = phase, closed
		if got := agentSession(in); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want %+v", phase, got, want)
		}
	}
}

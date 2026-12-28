package wire

import (
	"testing"

	"github.com/oversire/cli/internal/usage"
)

func TestSpanFixtures(t *testing.T) {
	roundTrip[AgentSpan](t, "agent-span")
	roundTrip[usage.AgentSpanAppend](t, "agent-span-append")
	roundTrip[AgentSpanAppendResult](t, "agent-span-append-result")
	roundTrip[usage.AgentSpanRowsPage](t, "agent-span-rows-page")
	roundTrip[AgentSpanReport](t, "agent-span-report")
	roundTrip[AgentSpanPage](t, "agent-span-page")
	roundTrip[AgentTimePage](t, "agent-time-page")
	roundTrip[AgentSpanTieRequest](t, "agent-span-tie-request")
	roundTrip[AgentSpanTieResult](t, "agent-span-tie-result")
	roundTrip[AgentUntiedPage](t, "agent-untied-page")
}

func TestSpanTieGroups(t *testing.T) {
	for _, c := range []struct {
		tie             SpanTie
		inferred, fixed bool
	}{
		{TieTask, false, true}, {TiePrompt, false, true}, {TieLedger, false, true}, {TieSession, false, true}, {TieWorktree, false, true},
		{TieParent, true, false}, {TieEpic, true, false}, {usage.TieAction, true, false}, {TieKeys, true, false},
		{TieCreated, true, false}, {TieOrchestrator, true, false}, {TieCarry, true, false},
		{TieManual, false, true}, {"xyz", false, true}, {"", false, false},
	} {
		if c.tie.Inferred() != c.inferred || c.tie.Fixed() != c.fixed {
			t.Errorf("%q: inferred %v fixed %v", c.tie, c.tie.Inferred(), c.tie.Fixed())
		}
	}
}

func TestAgentTimeSplitAdd(t *testing.T) {
	var s AgentTimeSplit
	for _, k := range []SpanKind{SpanModel, usage.SpanMachine, SpanRemote, SpanYou, SpanTool, SpanSubagent, "nap"} {
		s.Add(k, 10)
	}
	if s != (AgentTimeSplit{Model: 10, Machine: 10, Remote: 10, You: 10, Tool: 10}) || s.Active() != 50 || s.IsZero() || !(AgentTimeSplit{}).IsZero() {
		t.Fatalf("%+v", s)
	}
}

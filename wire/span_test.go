package wire

import "testing"

func TestSpanFixtures(t *testing.T) {
	roundTrip[AgentSpan](t, "agent-span")
	roundTrip[AgentSpanAppend](t, "agent-span-append")
	roundTrip[AgentSpanAppendResult](t, "agent-span-append-result")
	roundTrip[AgentSpanRowsPage](t, "agent-span-rows-page")
	roundTrip[AgentSpanReport](t, "agent-span-report")
	roundTrip[AgentSpanPage](t, "agent-span-page")
	roundTrip[AgentTimePage](t, "agent-time-page")
}

func TestAgentTimeSplitAdd(t *testing.T) {
	var s AgentTimeSplit
	for _, k := range []SpanKind{SpanModel, SpanMachine, SpanRemote, SpanYou, SpanTool, SpanSubagent, "nap"} {
		s.Add(k, 10)
	}
	if s != (AgentTimeSplit{10, 10, 10, 10, 10}) || s.Active() != 50 || s.IsZero() || !(AgentTimeSplit{}).IsZero() {
		t.Fatalf("%+v", s)
	}
}

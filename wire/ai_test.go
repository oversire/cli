package wire

import "testing"

func TestAIFixtures(t *testing.T) {
	roundTrip[AITask](t, "ai-task")
	roundTrip[AIResult](t, "ai-result")
	roundTrip[AIUsage](t, "ai-usage")
	roundTrip[AIKeySet](t, "ai-key-set")
	roundTrip[AIOutput](t, "ai-output")
}

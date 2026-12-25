package wire

import "testing"

func TestAIFixtures(t *testing.T) {
	roundTrip[AITask](t, "ai-task")
	roundTrip[AIResult](t, "ai-result")
	roundTrip[AIUsage](t, "ai-usage")
	roundTrip[AIKeySet](t, "ai-key-set")
	roundTrip[AIOutput](t, "ai-output")
	roundTrip[GroomResult](t, "groom-result")
	roundTrip[GroomReview](t, "groom-review")
	roundTrip[GroomView](t, "groom-view")
	roundTrip[IntakeList](t, "intake-list")
	roundTrip[EnhanceView](t, "enhance-view")
}

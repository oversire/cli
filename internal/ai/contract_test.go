package ai_test

import (
	"testing"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/obs/contracttest"
)

func TestAIFixtures(t *testing.T) {
	contracttest.RoundTrip[ai.AITask](t, "ai-task")
	contracttest.RoundTrip[ai.AIResult](t, "ai-result")
	contracttest.RoundTrip[ai.AIUsage](t, "ai-usage")
	contracttest.RoundTrip[ai.AIKeySet](t, "ai-key-set")
	contracttest.RoundTrip[ai.AIOutput](t, "ai-output")
}

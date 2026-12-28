package problems_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/notify/problems"
)

func TestWebSettingsFixtures(t *testing.T) {
	contracttest.RoundTrip[problems.Problem](t, "problem")
	contracttest.RoundTrip[problems.ProblemsPage](t, "problems-page")
}

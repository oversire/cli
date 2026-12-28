package enhance_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/tracker/enhance"
)

func TestAIFixtures(t *testing.T) {
	contracttest.RoundTrip[enhance.View](t, "enhance-view")
}

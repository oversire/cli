package groom_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/tracker/groom"
)

func TestAIFixtures(t *testing.T) {
	contracttest.RoundTrip[groom.Result](t, "groom-result")
	contracttest.RoundTrip[groom.Review](t, "groom-review")
	contracttest.RoundTrip[groom.View](t, "groom-view")
}

package light_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/notify/light"
)

func TestNoticeFixtures(t *testing.T) {
	contracttest.RoundTrip[light.StatusLight](t, "status-light")
	contracttest.RoundTrip[light.StatusLightFrame](t, "status-light-frame")
}

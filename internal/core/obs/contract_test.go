package obs_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/obs/contracttest"
)

func TestWebSettingsFixtures(t *testing.T) {
	contracttest.RoundTrip[obs.LogLine](t, "log-line")
	contracttest.RoundTrip[obs.LogsPage](t, "logs-page")
	contracttest.RoundTrip[obs.LogsSettings](t, "logs-settings")
	contracttest.RoundTrip[obs.TracePage](t, "trace-page")
}

package launch_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/flow/launch"
)

func TestDaemonFixtures(t *testing.T) {
	contracttest.RoundTrip[launch.NewSession](t, "new-session")
	contracttest.RoundTrip[launch.SessionOptions](t, "session-options")
}

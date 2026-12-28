package notify_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/notify"
)

func TestDaemonFixtures(t *testing.T) {
	contracttest.RoundTrip[notify.DaemonInfo](t, "daemon-info")
}

func TestNoticeFixtures(t *testing.T) {
	contracttest.RoundTrip[notify.ClientState](t, "client-state")
	contracttest.RoundTrip[notify.Handoff](t, "handoff")
	contracttest.RoundTrip[notify.HandoffRef](t, "handoff-ref")
}

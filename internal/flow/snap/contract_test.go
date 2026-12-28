package snap_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/flow/snap"
)

func TestSnapFixtures(t *testing.T) {
	contracttest.RoundTrip[snap.SnapBasket](t, "snap-basket")
	contracttest.RoundTrip[snap.SnapList](t, "snap-list")
	contracttest.RoundTrip[snap.SnapAdded](t, "snap-added")
	contracttest.RoundTrip[snap.SnapSet](t, "snap-set")
	contracttest.RoundTrip[snap.SnapSend](t, "snap-send")
	contracttest.RoundTrip[snap.SnapSendResult](t, "snap-send-result")
}

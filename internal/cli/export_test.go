package cli

import (
	"context"
	"net/http"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify/alerts"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// tracker is the fake tracker of the tests.
type tracker interface {
	source.Tracker
	source.ItemKeyResolver
}

// FakeTracker gives the seam of the fake tracker: the external test file cannot name it.
func FakeTracker[T tracker](fake func() T) func() tracker {
	return func() tracker { return fake() }
}

// TestAdapters are the adapters that the tests of the package use. The package itself cannot import an adapter,
// so the external test file sets them.
var TestAdapters struct {
	Peer      func(*http.Client) fleet.Remote
	HubPair   func(ctx context.Context, hubURL, code, name string) (vendors.PairResult, error)
	HubCaller func(*http.Client) vendors.Hub
	Reports   func(base, token string) alerts.Hub
	Tracker   func() tracker
	CodeHost  func() vendors.Adapter
}

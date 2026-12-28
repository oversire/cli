package cli_test

import (
	"net/http"
	"os"
	"testing"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/cli"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify/alerts"
	"github.com/oversire/cli/internal/vendors"
)

func TestMain(m *testing.M) {
	for _, k := range []string{"CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "PI_SESSION_ID", "OMP_BASH_SESSION", "OVERSIRE_SESSION"} {
		os.Unsetenv(k)
	}
	cli.TestAdapters.Peer = func(hc *http.Client) fleet.Remote { return peer.New(hc) }
	cli.TestAdapters.HubPair = hub.Pair
	cli.TestAdapters.HubCaller = func(hc *http.Client) vendors.Hub { return hub.Caller{HTTP: hc} }
	cli.TestAdapters.Reports = func(base, token string) alerts.Hub { return hub.NewReports(base, token) }
	cli.TestAdapters.Tracker = cli.FakeTracker(adaptertest.NewFakeTracker)
	cli.TestAdapters.CodeHost = func() vendors.Adapter { return adaptertest.NewFakeCodeHost() }
	os.Exit(m.Run())
}

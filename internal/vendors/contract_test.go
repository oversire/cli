package vendors_test

import (
	"encoding/json"
	"testing"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/vendors"
)

func TestPairResultFixtures(t *testing.T) {
	contracttest.RoundTrip[vendors.PairResult](t, "pair-result")
}

func TestCloudLoginResultFixtures(t *testing.T) {
	contracttest.RoundTrip[vendors.CloudLoginResult](t, "cloud-login-result")
}

func TestWhoAmIFixtures(t *testing.T) { contracttest.RoundTrip[vendors.WhoAmI](t, "whoami") }

func TestCloudHandoverFixtures(t *testing.T) {
	contracttest.RoundTrip[vendors.CloudHandover](t, "cloud-handover")
}

func TestCloudHandoverAnswerFixtures(t *testing.T) {
	contracttest.RoundTrip[vendors.CloudHandoverAnswer](t, "cloud-handover-answer")
}

func TestDaemonFixtures(t *testing.T) {
	contracttest.RoundTrip[vendors.ProviderEvent](t, "provider-event")
	contracttest.RoundTrip[vendors.VendorRunArgs](t, "vendor-run-args")
	contracttest.RoundTrip[vendors.VendorRunOutput](t, "vendor-run-output")
	contracttest.RoundTrip[vendors.VendorCLIRow](t, "vendor-cli-row")
	contracttest.RoundTrip[vendors.VendorSkillArgs](t, "vendor-skill-args")
	contracttest.RoundTrip[vendors.VendorSkillOutput](t, "vendor-skill-output")
	contracttest.RoundTrip[vendors.VendorActionArgs](t, "vendor-action-args")
	contracttest.RoundTrip[vendors.VendorAccountAddArgs](t, "vendor-account-add-args")
	contracttest.RoundTrip[vendors.VendorAccountRow](t, "vendor-account-row")
	contracttest.RoundTrip[vendors.VendorChange](t, "vendor-change")
	contracttest.RoundTrip[vendors.VendorDataState](t, "vendor-data-state")
	contracttest.RoundTrip[vendors.VendorRefresh](t, "vendor-refresh")
	contracttest.RoundTrip[vendors.VendorRefreshAnswer](t, "vendor-refresh-answer")
}

func TestEventsPageDecodes(t *testing.T) {
	ev := contracttest.Fixtures(t, "provider-event")["daemon-session.json"]
	data := []byte(`{"events":[` + string(ev) + `],"head":12,"next":12,"more":false,"truncated":false}`)
	var p vendors.EventsPage
	if err := app.Decode(data, &p); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(p)
	contracttest.SameJSON(t, "events page", data, out)
}

func TestWebSettingsFixtures(t *testing.T) {
	contracttest.RoundTrip[vendors.VendorCatalog](t, "vendor-catalog")
}

func TestActionFixtures(t *testing.T) {
	contracttest.RoundTrip[vendors.PersonDetail](t, "person-detail")
}

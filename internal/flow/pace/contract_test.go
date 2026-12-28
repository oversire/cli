package pace_test

import (
	"encoding/json"
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/flow/pace"
)

func TestPaceFixtures(t *testing.T) {
	contracttest.RoundTrip[pace.PaceSettings](t, "pace-settings")
	contracttest.RoundTrip[pace.PacePage](t, "pace-page")
	contracttest.RoundTrip[pace.PaceHold](t, "pace-hold")
}

func TestDefaultPaceSettings(t *testing.T) {
	got, err := json.Marshal(pace.DefaultPaceSettings())
	if err != nil {
		t.Fatal(err)
	}
	want := contracttest.Fixtures(t, "pace-settings")["defaults.json"]
	contracttest.SameJSON(t, "defaults", want, got)
}

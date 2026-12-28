package settings_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/settings"
)

func TestDaemonFixtures(t *testing.T) {
	contracttest.RoundTrip[settings.ProjectReview](t, "project-review")
	contracttest.RoundTrip[settings.ProjectLinks](t, "project-links")
}

// OVERSIRE-789: an app before the rename sends landMerges. shipMerges wins, and Marshal writes only shipMerges.
func TestProjectReviewReadsOldLandMerges(t *testing.T) {
	var old settings.ProjectReview
	if err := json.Unmarshal([]byte(`{"project":"P","landMerges":true}`), &old); err != nil || !old.ShipMerges || old.Project != "P" {
		t.Fatal(err, old)
	}
	var both settings.ProjectReview
	if err := json.Unmarshal([]byte(`{"shipMerges":false,"landMerges":true}`), &both); err != nil || both.ShipMerges {
		t.Fatal(err, both)
	}
	b, _ := json.Marshal(old)
	if !strings.Contains(string(b), `"shipMerges":true`) || strings.Contains(string(b), "landMerges") {
		t.Fatal(string(b))
	}
}

func TestRunbookFixtures(t *testing.T) {
	contracttest.RoundTrip[settings.Runbook](t, "runbook")
}

func TestNoticeFixtures(t *testing.T) {
	contracttest.RoundTrip[settings.NoticeSettings](t, "notice-settings")
}

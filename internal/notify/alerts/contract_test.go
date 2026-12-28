package alerts_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/notify/alerts"
)

func TestWaitReportFixtures(t *testing.T) {
	contracttest.RoundTrip[alerts.WaitReport](t, "wait-report")
}

func TestWaitReportAnswerFixtures(t *testing.T) {
	contracttest.RoundTrip[alerts.WaitReportAnswer](t, "wait-report-answer")
}

func TestAlertOutcomeFixtures(t *testing.T) {
	contracttest.RoundTrip[alerts.AlertOutcome](t, "alert-outcome")
}

func TestAlertsLinkFixture(t *testing.T) { contracttest.RoundTrip[alerts.AlertsLink](t, "alerts-link") }

func TestAlertSettingsFixtures(t *testing.T) {
	contracttest.RoundTrip[alerts.AlertsState](t, "alerts-state")
	contracttest.RoundTrip[alerts.AlertSettings](t, "alert-settings")
	contracttest.RoundTrip[alerts.AlertSettingsPatch](t, "alert-settings-patch")
	contracttest.RoundTrip[alerts.AlertChannel](t, "alert-channel")
	contracttest.RoundTrip[alerts.AlertChannelAdd](t, "alert-channel-add")
	contracttest.RoundTrip[alerts.AlertChannelTest](t, "alert-channel-test")
	contracttest.RoundTrip[alerts.AlertTestResult](t, "alert-test-result")
	contracttest.RoundTrip[alerts.AlertHistoryPage](t, "alert-history-page")
}

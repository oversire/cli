package wire

import "testing"

func TestWaitReportFixtures(t *testing.T) { roundTrip[WaitReport](t, "wait-report") }

func TestWaitReportAnswerFixtures(t *testing.T) { roundTrip[WaitReportAnswer](t, "wait-report-answer") }

func TestAlertOutcomeFixtures(t *testing.T) { roundTrip[AlertOutcome](t, "alert-outcome") }

func TestAlertsLinkFixture(t *testing.T) { roundTrip[AlertsLink](t, "alerts-link") }

func TestPairResultFixtures(t *testing.T) { roundTrip[PairResult](t, "pair-result") }

func TestCloudLoginResultFixtures(t *testing.T) { roundTrip[CloudLoginResult](t, "cloud-login-result") }

func TestWhoAmIFixtures(t *testing.T) { roundTrip[WhoAmI](t, "whoami") }

func TestCloudHandoverFixtures(t *testing.T) { roundTrip[CloudHandover](t, "cloud-handover") }

func TestCloudHandoverAnswerFixtures(t *testing.T) {
	roundTrip[CloudHandoverAnswer](t, "cloud-handover-answer")
}

func TestAlertSettingsFixtures(t *testing.T) {
	roundTrip[AlertsState](t, "alerts-state")
	roundTrip[AlertSettings](t, "alert-settings")
	roundTrip[AlertSettingsPatch](t, "alert-settings-patch")
	roundTrip[AlertChannel](t, "alert-channel")
	roundTrip[AlertChannelAdd](t, "alert-channel-add")
	roundTrip[AlertChannelTest](t, "alert-channel-test")
	roundTrip[AlertTestResult](t, "alert-test-result")
	roundTrip[AlertHistoryPage](t, "alert-history-page")
}

package wire

import (
	"github.com/oversire/cli/internal/notify/alerts"
	"github.com/oversire/cli/internal/vendors"
)

// The types of the cloud alerts are in internal/notify/alerts (alerts.json).
type (
	WaitReport         = alerts.WaitReport
	WaitReportAnswer   = alerts.WaitReportAnswer
	AlertOutcome       = alerts.AlertOutcome
	AlertsLink         = alerts.AlertsLink
	AlertSettings      = alerts.AlertSettings
	AlertSettingsPatch = alerts.AlertSettingsPatch
	AlertChannel       = alerts.AlertChannel
	AlertChannelAdd    = alerts.AlertChannelAdd
	AlertChannelTest   = alerts.AlertChannelTest
	AlertTestResult    = alerts.AlertTestResult
	AlertHistoryPage   = alerts.AlertHistoryPage
	AlertsState        = alerts.AlertsState
)

// The cloud sign-in. Contract: account.json.
const (
	DeviceRoleClient = vendors.DeviceRoleClient
)

type (
	CloudLoginResult    = vendors.CloudLoginResult
	PairResult          = vendors.PairResult
	WhoAmI              = vendors.WhoAmI
	CloudHandover       = vendors.CloudHandover
	CloudHandoverAnswer = vendors.CloudHandoverAnswer
)

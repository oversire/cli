package wire

import (
	"github.com/oversire/cli/internal/notify/alerts"
	"github.com/oversire/cli/internal/vendors"
)

// The types of the cloud alerts are in internal/notify/alerts (alerts.json).
type (
	AlertRequest       = alerts.AlertRequest
	WaitReport         = alerts.WaitReport
	WaitReportAnswer   = alerts.WaitReportAnswer
	AlertOutcome       = alerts.AlertOutcome
	AlertsLink         = alerts.AlertsLink
	DaemonAlerts       = alerts.DaemonAlerts
	AlertSettings      = alerts.AlertSettings
	AlertSettingsPatch = alerts.AlertSettingsPatch
	AlertChannel       = alerts.AlertChannel
	AlertChannelAdd    = alerts.AlertChannelAdd
	AlertChannelTest   = alerts.AlertChannelTest
	AlertTestResult    = alerts.AlertTestResult
	AlertHistoryPage   = alerts.AlertHistoryPage
	AlertsState        = alerts.AlertsState
)

const AlertsReporting = alerts.AlertsReporting

var AlertRequests = alerts.AlertRequests

// The cloud sign-in. Contract: account.json.
const (
	DeviceRoleClient   = vendors.DeviceRoleClient
	DeviceRoleRunner   = vendors.DeviceRoleRunner
	DeviceRoleReporter = vendors.DeviceRoleReporter
)

type (
	CloudLoginResult    = vendors.CloudLoginResult
	PairResult          = vendors.PairResult
	WhoAmI              = vendors.WhoAmI
	CloudHandover       = vendors.CloudHandover
	CloudHandoverAnswer = vendors.CloudHandoverAnswer
)

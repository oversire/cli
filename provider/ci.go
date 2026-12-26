package provider

import "github.com/oversire/cli/internal/checks"

// The seam of a CI. internal/checks holds it.
type (
	CIProvider     = checks.CIProvider
	RunQuery       = checks.RunQuery
	CommitInterest = checks.CommitInterest
	CommitPoller   = checks.CommitPoller
	LogReader      = checks.LogReader
	JobRerunner    = checks.JobRerunner
	Dispatcher     = checks.Dispatcher
	DeployGate     = checks.DeployGate
	GateApprover   = checks.GateApprover
	StuckRun       = checks.StuckRun
)

const RunPageSize = checks.RunPageSize

var (
	StuckRuns       = checks.StuckRuns
	QueuedTooLongAt = checks.QueuedTooLongAt
)

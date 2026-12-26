package wire

import "github.com/oversire/cli/internal/checks"

// The CI stats of the Insights page of the home daemon. Contract: ci-stats.json.
// internal/checks holds them.
type (
	CITotals        = checks.CITotals
	CIStatsDay      = checks.CIStatsDay
	CITriggerStats  = checks.CITriggerStats
	CIWeekStats     = checks.CIWeekStats
	CIRepoStats     = checks.CIRepoStats
	CIWorkflowStats = checks.CIWorkflowStats
	CILongRun       = checks.CILongRun
	CIFailThenPass  = checks.CIFailThenPass
	CIRunnerWait    = checks.CIRunnerWait
	CIRerunTop      = checks.CIRerunTop
	CIStats         = checks.CIStats
)

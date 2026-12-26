package wire

import "github.com/oversire/cli/internal/checks"

// The CI stats of the Insights page of the home daemon. Contract: ci-stats.json.
// internal/checks holds them.
type (
	CITotals        = checks.CITotals
	CIRepoStats     = checks.CIRepoStats
	CIWorkflowStats = checks.CIWorkflowStats
	CIStats         = checks.CIStats
)

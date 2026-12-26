package wire

import (
	"time"

	"github.com/oversire/cli/internal/checks"
)

// The Insights stats of the home daemon. Contract: ci-stats.json and verify-stats.json.

// The stats of the CI are in internal/checks.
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

// VerifyCounts is the request counts of one period.
type VerifyCounts struct {
	Requests      int     `json:"requests"`
	Ran           int     `json:"ran"`
	Cached        int     `json:"cached"`
	Shared        int     `json:"shared"`
	CIJobsCovered *int    `json:"ciJobsCovered,omitempty"`
	SavedSeconds  float64 `json:"savedSeconds"`
}

type VerifySlots struct {
	Machine string  `json:"machine"`
	Used    float64 `json:"used"`
	Total   int     `json:"total"`
}

type VerifyWaits struct {
	MedianSeconds  float64    `json:"medianSeconds"`
	P90Seconds     float64    `json:"p90Seconds"`
	Over5Min       int        `json:"over5min"`
	PeakQueue      int        `json:"peakQueue"`
	PeakAt         *time.Time `json:"peakAt,omitempty"`
	MemoryPressure string     `json:"memoryPressure,omitempty"`
}

type VerifyRepoStats struct {
	Repo          string  `json:"repo"`
	Requests      int     `json:"requests"`
	CachedRate    float64 `json:"cachedRate"`
	MedianSeconds float64 `json:"medianSeconds"`
	Selected      *int    `json:"selected,omitempty"`
	Targets       *int    `json:"targets,omitempty"`
	MapKind       string  `json:"mapKind,omitempty"`
	MapState      string  `json:"mapState,omitempty"`
}

// VerifyStats is the body of GET /v1/verify/stats.
type VerifyStats struct {
	Days  int       `json:"days"`
	Org   string    `json:"org,omitempty"`
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	VerifyCounts
	Previous VerifyCounts      `json:"previous"`
	Slots    []VerifySlots     `json:"slots"`
	ByHour   []int             `json:"byHour"`
	Waits    VerifyWaits       `json:"waits"`
	Repos    []VerifyRepoStats `json:"repos"`
	// Bypass is nil when the daemon has no events table.
	Bypass *VerifyBypass `json:"bypass,omitempty"`
}

// VerifyBypassCounts are the test and build commands of the agents. Local includes Escapes.
type VerifyBypassCounts struct {
	Turns       int `json:"turns"`
	UnseenTurns int `json:"unseenTurns"`
	Verified    int `json:"verified"`
	Local       int `json:"local"`
	Escapes     int `json:"escapes"`
	Refused     int `json:"refused"`
	// HookBypasses counts the git commands that skip the git hooks.
	HookBypasses int `json:"hookBypasses,omitempty"`
}

// Add adds the counts of o.
func (c *VerifyBypassCounts) Add(o VerifyBypassCounts) {
	c.Turns += o.Turns
	c.UnseenTurns += o.UnseenTurns
	c.Verified += o.Verified
	c.Local += o.Local
	c.Escapes += o.Escapes
	c.Refused += o.Refused
	c.HookBypasses += o.HookBypasses
}

// VerifyBypassRow is the counts of one agent (harness/model) or one repo. An empty name is no repo.
type VerifyBypassRow struct {
	Name string `json:"name"`
	VerifyBypassCounts
}

// VerifyBypass is the use of Verify by the agents, from the turn.ended rows of the period.
type VerifyBypass struct {
	VerifyBypassCounts
	Agents []VerifyBypassRow `json:"agents"`
	Repos  []VerifyBypassRow `json:"repos"`
}

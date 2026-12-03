package wire

import "time"

// The Insights stats of the home daemon. Contract: ci-stats.json and verify-stats.json.

// CITotals is the totals of one period.
type CITotals struct {
	Runs          int     `json:"runs"`
	Minutes       float64 `json:"minutes"`
	PassRate      float64 `json:"passRate"`
	MedianMinutes float64 `json:"medianMinutes"`
	P90Minutes    float64 `json:"p90Minutes"`
	Reruns        int     `json:"reruns"`
	Hung          int     `json:"hung"`
	HungMinutes   float64 `json:"hungMinutes,omitempty"`
	FailedRate    float64 `json:"failedRate"`
}

type CIStatsDay struct {
	Day             string  `json:"day"`
	Minutes         float64 `json:"minutes"`
	PreviousMinutes float64 `json:"previousMinutes"`
}

type CITriggerStats struct {
	Event   string  `json:"event"`
	Minutes float64 `json:"minutes"`
	Runs    int     `json:"runs"`
}

type CIWeekStats struct {
	WeekStart string  `json:"weekStart"`
	Runs      int     `json:"runs"`
	Minutes   float64 `json:"minutes"`
}

type CIRepoStats struct {
	Repo            string  `json:"repo"`
	Org             string  `json:"org"`
	Runs            int     `json:"runs"`
	Minutes         float64 `json:"minutes"`
	PreviousMinutes float64 `json:"previousMinutes"`
	PassRate        float64 `json:"passRate"`
	MedianMinutes   float64 `json:"medianMinutes"`
	P90Minutes      float64 `json:"p90Minutes"`
	Findings        int     `json:"findings"`
}

type CIWorkflowStats struct {
	Repo     string `json:"repo"`
	Workflow string `json:"workflow"`
	Path     string `json:"path,omitempty"`
	// Trigger is the events, most minutes first, with ", " between them.
	Trigger    string  `json:"trigger"`
	Runs       int     `json:"runs"`
	Minutes    float64 `json:"minutes"`
	AvgMinutes float64 `json:"avgMinutes"`
	Failed     int     `json:"failed"`
}

type CILongRun struct {
	Repo       string     `json:"repo"`
	Workflow   string     `json:"workflow"`
	Run        string     `json:"run"`
	Number     int        `json:"number"`
	URL        string     `json:"url"`
	Minutes    float64    `json:"minutes"`
	Conclusion string     `json:"conclusion"`
	Event      string     `json:"event,omitempty"`
	At         *time.Time `json:"at,omitempty"`
}

// CIFailThenPass is a failed run, then a passed run of the same workflow on one commit. A rerun gives the same id two times.
type CIFailThenPass struct {
	Repo      string  `json:"repo"`
	Workflow  string  `json:"workflow"`
	Event     string  `json:"event,omitempty"`
	SHA       string  `json:"sha"`
	FailedRun string  `json:"failedRun"`
	PassedRun string  `json:"passedRun"`
	Minutes   float64 `json:"minutes"`
}

type CIRunnerWait struct {
	MedianSeconds  float64 `json:"medianSeconds"`
	P90Seconds     float64 `json:"p90Seconds"`
	TopRepo        string  `json:"topRepo,omitempty"`
	TopRepoSeconds float64 `json:"topRepoSeconds,omitempty"`
}

type CIRerunTop struct {
	Repo   string `json:"repo"`
	Reruns int    `json:"reruns"`
}

// CIStats is the body of GET /v1/ci/stats.
type CIStats struct {
	Days         int               `json:"days"`
	Org          string            `json:"org,omitempty"`
	Since        time.Time         `json:"since"`
	Until        time.Time         `json:"until"`
	PreviousDays int               `json:"previousDays,omitempty"`
	Current      CITotals          `json:"current"`
	Previous     CITotals          `json:"previous"`
	Daily        []CIStatsDay      `json:"daily"`
	ByTrigger    []CITriggerStats  `json:"byTrigger"`
	Weekly       []CIWeekStats     `json:"weekly"`
	Repos        []CIRepoStats     `json:"repos"`
	Workflows    []CIWorkflowStats `json:"workflows"`
	Longest      []CILongRun       `json:"longest"`
	FailThenPass []CIFailThenPass  `json:"failThenPass"`
	RunnerWait   CIRunnerWait      `json:"runnerWait"`
	RerunTop     *CIRerunTop       `json:"rerunTop,omitempty"`
	ReleaseShare float64           `json:"releaseShare"`
}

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
}

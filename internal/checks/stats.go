package checks

import "time"

// The Insights stats of the CI. Contract: ci-stats.json.

// The totals of one period.
//
//contract:ci-stats
type CITotals struct {
	Runs    int     `json:"runs" contract:"minimum=0"`
	Minutes float64 `json:"minutes" contract:"minimum=0"`
	// Passed runs over the runs that passed or failed.
	PassRate float64 `json:"passRate" contract:"minimum=0 maximum=1"`
	// The median wall time of a completed run.
	MedianMinutes float64 `json:"medianMinutes" contract:"minimum=0"`
	P90Minutes    float64 `json:"p90Minutes" contract:"minimum=0"`
	// Runs with more than one attempt.
	Reruns int `json:"reruns" contract:"minimum=0"`
	// Runs longer than 3 times the median of the workflow (and 30 min), or longer than 6 h.
	Hung        int     `json:"hung" contract:"minimum=0"`
	HungMinutes float64 `json:"hungMinutes,omitempty" contract:"minimum=0"`
	// Failed runs over the runs that passed or failed.
	FailedRate float64 `json:"failedRate" contract:"minimum=0 maximum=1"`
}

// The minutes of one day, and of the same day of the period before.
//
//contract:ci-stats
type CIStatsDay struct {
	Day             string  `json:"day" contract:"ref=Day"`
	Minutes         float64 `json:"minutes" contract:"minimum=0"`
	PreviousMinutes float64 `json:"previousMinutes" contract:"minimum=0"`
}

// The runs of one event (push, pull_request, workflow_dispatch, ...).
//
//contract:ci-stats
type CITriggerStats struct {
	Event   string  `json:"event"`
	Minutes float64 `json:"minutes" contract:"minimum=0"`
	Runs    int     `json:"runs" contract:"minimum=0"`
}

// The runs of 7 days from weekStart.
//
//contract:ci-stats
type CIWeekStats struct {
	WeekStart string  `json:"weekStart" contract:"ref=Day"`
	Runs      int     `json:"runs" contract:"minimum=0"`
	Minutes   float64 `json:"minutes" contract:"minimum=0"`
}

// The totals of one repo in the period.
//
//contract:ci-stats
type CIRepoStats struct {
	// owner/name
	Repo            string  `json:"repo"`
	Org             string  `json:"org"`
	Runs            int     `json:"runs" contract:"minimum=0"`
	Minutes         float64 `json:"minutes" contract:"minimum=0"`
	PreviousMinutes float64 `json:"previousMinutes" contract:"minimum=0"`
	PassRate        float64 `json:"passRate" contract:"minimum=0 maximum=1"`
	MedianMinutes   float64 `json:"medianMinutes" contract:"minimum=0"`
	P90Minutes      float64 `json:"p90Minutes" contract:"minimum=0"`
	// Open findings of the repo.
	Findings int `json:"findings" contract:"minimum=0"`
}

// The runs of one workflow of a repo.
//
//contract:ci-stats
type CIWorkflowStats struct {
	Repo     string `json:"repo"`
	Workflow string `json:"workflow"`
	Path     string `json:"path,omitempty"`
	// The events of the runs, most minutes first, with ", " between them.
	Trigger    string  `json:"trigger"`
	Runs       int     `json:"runs" contract:"minimum=0"`
	Minutes    float64 `json:"minutes" contract:"minimum=0"`
	AvgMinutes float64 `json:"avgMinutes" contract:"minimum=0"`
	Failed     int     `json:"failed" contract:"minimum=0"`
}

// One of the longest runs.
//
//contract:ci-stats
type CILongRun struct {
	Repo     string `json:"repo"`
	Workflow string `json:"workflow"`
	// The run id.
	Run    string `json:"run"`
	Number int    `json:"number" contract:"minimum=0"`
	URL    string `json:"url"`
	// Wall time.
	Minutes    float64    `json:"minutes" contract:"minimum=0"`
	Conclusion string     `json:"conclusion"`
	Event      string     `json:"event,omitempty"`
	At         *time.Time `json:"at,omitempty"`
}

// A failed run, then a passed run of the same workflow on the same commit. A rerun of one run gives the same id
// two times.
//
//contract:ci-stats
type CIFailThenPass struct {
	Repo      string `json:"repo"`
	Workflow  string `json:"workflow"`
	Event     string `json:"event,omitempty"`
	SHA       string `json:"sha"`
	FailedRun string `json:"failedRun"`
	PassedRun string `json:"passedRun"`
	// The minutes of the failed attempts.
	Minutes float64 `json:"minutes" contract:"minimum=0"`
}

// The time from the queue of a job to its start.
//
//contract:ci-stats
type CIRunnerWait struct {
	MedianSeconds float64 `json:"medianSeconds" contract:"minimum=0"`
	P90Seconds    float64 `json:"p90Seconds" contract:"minimum=0"`
	// The repo with the longest median wait.
	TopRepo        string  `json:"topRepo,omitempty"`
	TopRepoSeconds float64 `json:"topRepoSeconds,omitempty" contract:"minimum=0"`
}

// The repo with the most reruns.
//
//contract:ci-stats
type CIRerunTop struct {
	Repo   string `json:"repo"`
	Reruns int    `json:"reruns" contract:"minimum=0"`
}

// The CI stats of the last `days` days against the days before.
// Go-only: the body of GET /v1/ci/stats.
//
//contract:ci-stats
type CIStats struct {
	Days int `json:"days" contract:"enum=7|30"`
	// The organization filter. Absent: all organizations.
	Org   string    `json:"org,omitempty"`
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	// The days of the period before that the Book holds. Less than days when the history is short.
	PreviousDays int               `json:"previousDays,omitempty" contract:"minimum=0"`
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
	// The share of the minutes in release, deploy and publish workflows, and in dispatch events.
	ReleaseShare float64 `json:"releaseShare" contract:"minimum=0 maximum=1"`
	// The Markdown report of the stats for an agent. Only with ?report=1.
	Report string `json:"report,omitempty"`
}

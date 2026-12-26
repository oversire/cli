package ci

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
)

const etaWindow = 3 * 24 * time.Hour

// runSet is the runs of one answer.
type runSet []checks.CIRunView

func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

func workflowOf(r checks.CIRun) string {
	if r.WorkflowName != "" {
		return r.WorkflowName
	}
	return r.Name
}

// runView converts a run of the runs doc. The caller adds the duration and the ETA.
func runView(r checks.CIRun) checks.CIRunView {
	return checks.CIRunView{ID: r.ID, Attempt: max(r.Attempt, 1), Name: r.Name, Workflow: workflowOf(r), Status: r.Status,
		Conclusion: r.Conclusion, Branch: r.HeadBranch, SHA: r.HeadSha, Event: r.Event, URL: r.URL, StartedAt: r.StartedAt,
		UpdatedAt: r.UpdatedAt}
}

// newer tells if run a is newer than run b: a higher id, else a higher attempt. Run ids grow with time.
func newer(a, b checks.CIRunView) bool {
	x, ex := strconv.ParseInt(a.ID, 10, 64)
	y, ey := strconv.ParseInt(b.ID, 10, 64)
	switch {
	case a.ID == b.ID:
		return a.Attempt > b.Attempt
	case ex == nil && ey == nil:
		return x > y
	}
	return a.ID > b.ID
}

// latest keeps the newest attempt of the newest run of each workflow. A rerun thus replaces the old result.
func (s runSet) latest() runSet {
	best := map[string]int{}
	var out runSet
	for _, v := range s {
		i, ok := best[v.Workflow]
		switch {
		case !ok:
			best[v.Workflow] = len(out)
			out = append(out, v)
		case newer(v, out[i]):
			out[i] = v
		}
	}
	return out
}

func failed(conclusion string) bool { return checks.CIFailedConclusion(conclusion) }

// endsEarly tells if a failure in r ends a wait before all runs and checks end.
func endsEarly(r checks.CIRollup, until checks.CIWaitUntil) bool {
	if until == checks.CIUntilAll {
		return false
	}
	for _, c := range r.Checks {
		if c.State == checks.CICheckFailure {
			return true
		}
	}
	for _, v := range r.Runs {
		switch {
		case v.Status == "completed" && failed(v.Conclusion):
			return true
		case until != checks.CIUntilRun && v.Status != "completed" && len(v.FailedJobs()) > 0:
			return true
		}
	}
	return false
}

// state gives the rollup state and done. Done is true when no run or check can change. No run and no check is not done:
// a run can still start.
func (s runSet) state(others []checks.CICheck) (checks.CIRollupState, bool) {
	if len(s) == 0 && len(others) == 0 {
		return checks.CINone, false
	}
	var t tally
	for _, v := range s {
		t.addRun(v)
	}
	for _, c := range others {
		t.addCheck(c)
	}
	switch {
	case t.fail:
		return checks.CIFailure, !t.run && !t.pend
	case t.run:
		return checks.CIRunning, false
	case t.pend:
		return checks.CIPending, false
	case t.cancel:
		return checks.CICancelled, true
	}
	return checks.CISuccess, true
}

// tally records what the runs and the checks of a set do.
type tally struct{ fail, run, pend, cancel bool }

func (t *tally) addRun(v checks.CIRunView) {
	if v.Status != "completed" && len(v.FailedJobs()) > 0 {
		t.fail = true
	}
	switch {
	case v.Status == "in_progress":
		t.run = true
	case v.Status != "completed":
		t.pend = true
	case failed(v.Conclusion):
		t.fail = true
	case v.Conclusion == "cancelled":
		t.cancel = true
	}
}

func (t *tally) addCheck(c checks.CICheck) {
	switch c.State {
	case checks.CICheckFailure:
		t.fail = true
	case checks.CICheckRunning:
		t.run = true
	case checks.CICheckPending:
		t.pend = true
	case checks.CICheckCancelled:
		t.cancel = true
	}
}

// eta is the mean duration of the completed runs of the workflow in the last 3 days. It is the rule of
// Run.estimatedTotal(history:now:) in the app.
func eta(history []checks.CIRun, workflow string, now time.Time) (time.Duration, bool) {
	var sum time.Duration
	var n int
	for _, r := range history {
		start := parseTime(r.StartedAt)
		if start.IsZero() {
			start = parseTime(r.CreatedAt)
		}
		end := parseTime(r.UpdatedAt)
		if workflowOf(r) != workflow || r.Status != "completed" || start.IsZero() || start.Before(now.Add(-etaWindow)) || end.IsZero() {
			continue
		}
		if d := end.Sub(start); d > 0 {
			sum += d
			n++
		}
	}
	if n == 0 {
		return 0, false
	}
	return sum / time.Duration(n), true
}

// rev is the first 12 hex chars of the hash of the state, the runs and the checks. The duration and the ETA grow with the
// clock, and the freshness fields change without a change of the CI, so the hash leaves them out.
func rev(r checks.CIRollup) string {
	runs := make([]checks.CIRunView, len(r.Runs))
	for i, v := range r.Runs {
		v.DurationS, v.ETAS = 0, 0
		runs[i] = v
	}
	others := r.Checks
	if others == nil {
		others = []checks.CICheck{}
	}
	b, _ := json.Marshal(struct {
		State  checks.CIRollupState `json:"state"`
		Runs   []checks.CIRunView   `json:"runs"`
		Checks []checks.CICheck     `json:"checks"`
	}{r.State, runs, others})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:12]
}

// keepWorkflows keeps the runs of the named workflows. No names keeps all.
func (s runSet) keepWorkflows(names []string) runSet {
	if len(names) == 0 {
		return s
	}
	out := runSet{}
	for _, v := range s {
		for _, n := range names {
			if strings.EqualFold(v.Workflow, n) {
				out = append(out, v)
				break
			}
		}
	}
	return out
}

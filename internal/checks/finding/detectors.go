package finding

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
)

// The numbers are defaults. The tests fix them.
const (
	passedInputsMin  = 3     // runs on a passed tree
	passedInputsHigh = 60.0  // minutes for severity high
	doubleTriggerMin = 1     // commits
	staleRunsMin     = 3     // overlaps
	staleRunsMinutes = 15.0  // minutes of overlap
	noTimeoutRatio   = 3.0   // run time over the median
	noTimeoutMinRuns = 3     // runs for a median
	noTimeoutFloor   = 30.0  // minutes: a shorter run is not a finding
	noTimeoutHigh    = 120.0 // minutes for severity high
	coldBuildMinutes = 10.0  // minutes of a job
	coldBuildMin     = 3     // runs
	coldBuildMedium  = 120.0 // minutes in the window for severity medium
	releaseTestsMin  = 2     // runs
	fanOutWindow     = 5 * time.Minute
	fanOutMin        = 3
	flakyMin         = 2
	rerunsShare      = 0.10
	rerunsMinRuns    = 20
	rerunsMedium     = 0.25
	pushFailShare    = 0.30
	pushMinRuns      = 10
	pushBeforeMin    = 3
	rateQuiet        = 3 * 24 * time.Hour
)

// Detectors gives the 12 detectors in a fixed order.
func Detectors() []Detector {
	return []Detector{NewPassedInputs(), NewDoubleTrigger(), NewStaleRuns(), NewNoTimeout(), NewColdBuild(), NewReleaseTestsAgain(),
		NewFanOut(), NewFlaky(), NewReruns(), NewPushBeforePass(), NewMachineSetup(), NewMapError()}
}

type meta struct {
	id, rule string
	traits   Traits
}

func (m meta) ID() string     { return m.id }
func (m meta) Rule() string   { return m.rule }
func (m meta) Traits() Traits { return m.traits }

func workflowFacts(in Input) WorkflowFacts {
	if in.Workflows == nil {
		return NoWorkflows{}
	}
	return in.Workflows
}

func sumCost(runs []ci.HistoryRun) float64 {
	var s float64
	for _, r := range runs {
		s += r.Cost()
	}
	return s
}

// attemptsOf gives each attempt of a run. An attempt that the Book does not know counts as failed, because a rerun follows
// a failure or a cancel.
func attemptsOf(h ci.HistoryRun) []ci.AttemptSummary {
	n := max(h.Run.Attempt, 1)
	if h.JobsKnown {
		for _, a := range h.Attempts {
			n = max(n, a.Attempt)
		}
	}
	out := make([]ci.AttemptSummary, n)
	for i := range out {
		out[i] = ci.AttemptSummary{Attempt: i + 1, Conclusion: "failure", Minutes: h.Minutes()}
	}
	out[n-1].Conclusion = h.Run.Conclusion
	if h.JobsKnown {
		for _, a := range h.Attempts {
			out[a.Attempt-1] = a
		}
	}
	return out
}

func failed(conclusion string) bool {
	return conclusion == "failure" || conclusion == "timed_out" || conclusion == "startup_failure"
}

// extraMinutes is the time of the attempts that failed before the last one.
func extraMinutes(h ci.HistoryRun) float64 {
	as := attemptsOf(h)
	var s float64
	for _, a := range as[:len(as)-1] {
		s += a.Minutes
	}
	return s
}

// -- passedInputs

type passedInputs struct{ meta }

func NewPassedInputs() Detector {
	return passedInputs{meta{id: "passedInputs", rule: "A run starts on a tree id that already passed in the same workflow, for example the run on main after a merge.",
		traits: Traits{}}}
}

// treeLedger asks the ledger for a local pass of a tree, until the ledger tells that it is not there.
type treeLedger struct{ view LedgerView }

func (l *treeLedger) passed(r ci.HistoryRun) bool {
	if l.view == nil || r.Run.Event != "push" && r.Run.Event != "pull_request" {
		return false
	}
	ok, err := l.view.PassedTree(r.Repo, r.Run.HeadTreeID, r.Created())
	if errors.Is(err, ErrNoLedger) {
		l.view = nil
	}
	return err == nil && ok
}

// sameTreeCounts tells if a run on a tree that passed is waste. A run of a schedule, of a person or of another repo is wanted.
func sameTreeCounts(r ci.HistoryRun) bool {
	switch r.Run.Event {
	case "schedule", "workflow_dispatch", "repository_dispatch":
		return false
	}
	return r.Run.HeadTreeID != ""
}

// passedRuns gives the runs of one workflow on a tree that passed before. onMain counts those on the default branch,
// local counts those whose tree passed on a local run only.
func passedRuns(runs []ci.HistoryRun, ledger *treeLedger) (hits []ci.HistoryRun, onMain, local int) {
	passed := map[string]time.Time{} // tree → end of the first pass
	for _, r := range runs {
		if !sameTreeCounts(r) {
			continue
		}
		tree := r.Run.HeadTreeID
		at, seen := passed[tree]
		redundant := seen && !r.Created().Before(at)
		if !redundant && ledger.passed(r) {
			redundant = true
			local++
		}
		if redundant {
			hits = append(hits, r)
			if isDefaultBranch(r.Run.HeadBranch) {
				onMain++
			}
		}
		if !seen && completed(r) && r.Run.Conclusion == "success" {
			passed[tree] = end(r)
		}
	}
	return hits, onMain, local
}

func (d passedInputs) Detect(in Input) []Candidate {
	var out []Candidate
	ledger := &treeLedger{in.Ledger}
	for _, g := range byWorkflow(in.Runs) {
		hits, onMain, local := passedRuns(g, ledger)
		if len(hits) < passedInputsMin {
			continue
		}
		note := fmt.Sprintf("%d runs on a tree that passed before, %d of them on the default branch.", len(hits), onMain)
		if local > 0 {
			note += fmt.Sprintf(" %d trees passed on a local run.", local)
		}
		ev := evidenceOf(hits, ci.HistoryRun.Cost, note)
		sev := checks.SeverityMedium
		if ev.Minutes >= passedInputsHigh {
			sev = checks.SeverityHigh
		}
		out = append(out, Candidate{Detector: d.id, Repo: g[0].Repo, Subject: workflowID(g[0]), Workflow: workflowName(g[0]),
			Title: workflowName(g[0]) + " runs again on a tree that passed", Severity: sev, Evidence: ev, Minutes30d: ev.Minutes, Fix: checks.FixWorkOrder})
	}
	return sortCandidates(out)
}

// -- doubleTrigger

type doubleTrigger struct{ meta }

func NewDoubleTrigger() Detector {
	return doubleTrigger{meta{id: "doubleTrigger", rule: "One commit starts the same workflow by push and by pull_request.", traits: Traits{PerRun: true}}}
}

func (d doubleTrigger) Detect(in Input) []Candidate {
	var out []Candidate
	for _, g := range byWorkflow(in.Runs) {
		bySHA := map[string]map[string][]ci.HistoryRun{}
		var order []string
		for _, r := range g {
			if r.Run.HeadSha == "" || r.Run.Event != "push" && r.Run.Event != "pull_request" {
				continue
			}
			if bySHA[r.Run.HeadSha] == nil {
				bySHA[r.Run.HeadSha] = map[string][]ci.HistoryRun{}
				order = append(order, r.Run.HeadSha)
			}
			bySHA[r.Run.HeadSha][r.Run.Event] = append(bySHA[r.Run.HeadSha][r.Run.Event], r)
		}
		var dup []ci.HistoryRun
		shas := 0
		for _, sha := range order {
			push, pr := bySHA[sha]["push"], bySHA[sha]["pull_request"]
			if len(push) == 0 || len(pr) == 0 {
				continue
			}
			shas++
			if sumCost(push) <= sumCost(pr) {
				dup = append(dup, push...)
			} else {
				dup = append(dup, pr...)
			}
		}
		if shas < doubleTriggerMin {
			continue
		}
		ev := evidenceOf(dup, ci.HistoryRun.Cost, fmt.Sprintf("Commits that started this workflow by push and by pull_request: %d.", shas))
		out = append(out, Candidate{Detector: d.id, Repo: g[0].Repo, Subject: workflowID(g[0]), Workflow: workflowName(g[0]),
			Title: workflowName(g[0]) + " runs twice for one commit", Severity: checks.SeverityMedium, Evidence: ev, Minutes30d: ev.Minutes, Fix: checks.FixWorkOrder})
	}
	return sortCandidates(out)
}

// -- staleRuns

type staleRuns struct{ meta }

func NewStaleRuns() Detector {
	return staleRuns{meta{id: "staleRuns", rule: "Two runs of one workflow and branch run at the same time and the newer push does not cancel the older run.", traits: Traits{}}}
}

// overlaps gives the runs that went on after a newer push of the same branch, and the minutes of the overlap of each run.
func overlaps(runs []ci.HistoryRun) (hits []ci.HistoryRun, minutes map[string]float64) {
	var branches []string
	by := map[string][]ci.HistoryRun{}
	for _, r := range runs {
		b := r.Run.HeadBranch
		if b == "" || isDefaultBranch(b) || !completed(r) {
			continue
		}
		if by[b] == nil {
			branches = append(branches, b)
		}
		by[b] = append(by[b], r)
	}
	minutes = map[string]float64{}
	for _, b := range branches {
		rs := by[b]
		sort.SliceStable(rs, func(i, j int) bool { return start(rs[i]).Before(start(rs[j])) })
		for i := 0; i+1 < len(rs); i++ {
			older, newer := rs[i], rs[i+1]
			if older.Run.Conclusion == "cancelled" || !start(newer).Before(end(older)) {
				continue
			}
			minutes[older.Run.ID] = end(older).Sub(start(newer)).Minutes()
			hits = append(hits, older)
		}
	}
	return hits, minutes
}

func (d staleRuns) Detect(in Input) []Candidate {
	var out []Candidate
	for _, g := range byWorkflow(in.Runs) {
		hits, overlap := overlaps(g)
		var total float64
		for _, m := range overlap {
			total += m
		}
		if len(hits) < staleRunsMin || total < staleRunsMinutes {
			continue
		}
		note := fmt.Sprintf("%d runs went on after a newer push of the same branch.", len(hits))
		if text, ok := workflowFacts(in).File(g[0].Repo, g[0].Run.WorkflowPath); !ok {
			note += " Concurrency not checked: no local checkout."
		} else if strings.Contains(text, "concurrency") {
			continue
		}
		ev := evidenceOf(hits, func(h ci.HistoryRun) float64 { return overlap[h.Run.ID] }, note)
		out = append(out, Candidate{Detector: d.id, Repo: g[0].Repo, Subject: workflowID(g[0]), Workflow: workflowName(g[0]),
			Title: workflowName(g[0]) + " has no concurrency group", Severity: checks.SeverityMedium, Evidence: ev, Minutes30d: ev.Minutes, Fix: checks.FixWorkOrder})
	}
	return sortCandidates(out)
}

// -- noTimeout

type noTimeout struct{ meta }

func NewNoTimeout() Detector {
	return noTimeout{meta{id: "noTimeout", rule: "A run lasts more than 3 times the median of its workflow and the workflow file has no timeout-minutes.",
		traits: Traits{PerRun: true}}}
}

func median(xs []float64) float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

func (d noTimeout) Detect(in Input) []Candidate {
	var out []Candidate
	for _, g := range byWorkflow(in.Runs) {
		var ms []float64
		for _, r := range g {
			if m := r.Minutes(); completed(r) && m > 0 {
				ms = append(ms, m)
			}
		}
		if len(ms) < noTimeoutMinRuns {
			continue
		}
		med := median(ms)
		var long []ci.HistoryRun
		var longest float64
		for _, r := range g {
			if m := r.Minutes(); completed(r) && m > noTimeoutFloor && m > noTimeoutRatio*med {
				long = append(long, r)
				longest = max(longest, m)
			}
		}
		if len(long) == 0 {
			continue
		}
		note := fmt.Sprintf("%d runs took more than 3 times the median of %.0f min.", len(long), med)
		if text, ok := workflowFacts(in).File(g[0].Repo, g[0].Run.WorkflowPath); !ok {
			note += " Limit not checked: no local checkout."
		} else if strings.Contains(text, "timeout-minutes") {
			continue
		}
		sev := checks.SeverityMedium
		if longest > noTimeoutHigh {
			sev = checks.SeverityHigh
		}
		ev := evidenceOf(long, ci.HistoryRun.Minutes, note)
		out = append(out, Candidate{Detector: d.id, Repo: g[0].Repo, Subject: workflowID(g[0]), Workflow: workflowName(g[0]),
			Title: workflowName(g[0]) + " workflow has no timeout", Severity: sev, Evidence: ev, Minutes30d: ev.Minutes, Fix: checks.FixWorkOrder})
	}
	return sortCandidates(out)
}

// -- coldBuild

type coldBuild struct{ meta }

func NewColdBuild() Detector {
	return coldBuild{meta{id: "coldBuild", rule: "A job takes more than 10 min and has no step that restores a cache.", traits: Traits{}}}
}

func (d coldBuild) Detect(in Input) []Candidate {
	type group struct {
		repo, wf, name, job string
		runs                []ci.HistoryRun
		cost                map[string]float64
	}
	var order []string
	groups := map[string]*group{}
	for _, r := range in.Runs {
		for _, j := range r.Jobs {
			m := ci.JobMinutes(j)
			if m <= coldBuildMinutes || len(j.Steps) == 0 || hasCacheStep(j) {
				continue
			}
			k := r.Repo + "|" + workflowID(r) + "|" + j.Name
			g := groups[k]
			if g == nil {
				g = &group{repo: r.Repo, wf: workflowID(r), name: workflowName(r), job: j.Name, cost: map[string]float64{}}
				groups[k] = g
				order = append(order, k)
			}
			if _, ok := g.cost[r.Run.ID]; !ok {
				g.runs = append(g.runs, r)
			}
			g.cost[r.Run.ID] += m
		}
	}
	var out []Candidate
	for _, k := range order {
		g := groups[k]
		if len(g.runs) < coldBuildMin {
			continue
		}
		ev := evidenceOf(g.runs, func(h ci.HistoryRun) float64 { return g.cost[h.Run.ID] }, fmt.Sprintf("%d runs of the job took more than 10 min with no cache step.", len(g.runs)))
		sev := checks.SeverityLow
		if ev.Minutes >= coldBuildMedium {
			sev = checks.SeverityMedium
		}
		out = append(out, Candidate{Detector: d.id, Repo: g.repo, Subject: g.wf + "#" + g.job, Workflow: g.name,
			Title: "Job " + g.job + " in " + g.name + " has no cache step", Severity: sev, Evidence: ev, Minutes30d: ev.Minutes, Fix: checks.FixWorkOrder})
	}
	return sortCandidates(out)
}

func hasCacheStep(j checks.CIJob) bool {
	for _, s := range j.Steps {
		if strings.Contains(strings.ToLower(s.Name), "cache") {
			return true
		}
	}
	return false
}

// -- releaseTestsAgain

var (
	releaseRe = regexp.MustCompile(`(?i)release|deploy|publish|\btag`)
	testRe    = regexp.MustCompile(`(?i)\b(tests?|unit|e2e|pytest|jest|vitest|lint)\b`)
)

type releaseTestsAgain struct{ meta }

func NewReleaseTestsAgain() Detector {
	return releaseTestsAgain{meta{id: "releaseTestsAgain", rule: "A release, deploy or tag workflow runs test steps on a tree that already passed in another workflow.", traits: Traits{}}}
}

func stepMinutes(s checks.CIStep) float64 {
	a, b := parse(s.StartedAt), parse(s.CompletedAt)
	if a.IsZero() || b.IsZero() || b.Before(a) {
		return 0
	}
	return b.Sub(a).Minutes()
}

// testMinutes is the time of the test jobs of a run, or of the test steps of its other jobs.
func testMinutes(r ci.HistoryRun) float64 {
	var s float64
	for _, j := range r.Jobs {
		if testRe.MatchString(j.Name) {
			s += ci.JobMinutes(j)
			continue
		}
		for _, st := range j.Steps {
			if testRe.MatchString(st.Name) {
				s += stepMinutes(st)
			}
		}
	}
	return s
}

func isRelease(r ci.HistoryRun) bool {
	return releaseRe.MatchString(workflowName(r)) || releaseRe.MatchString(workflowID(r)) || r.Run.Event == "release"
}

func (d releaseTestsAgain) Detect(in Input) []Candidate {
	type pass struct {
		wf  string
		end time.Time
	}
	passes := map[string][]pass{} // repo|tree
	for _, r := range in.Runs {
		if t := r.Run.HeadTreeID; t != "" && completed(r) && r.Run.Conclusion == "success" {
			passes[r.Repo+"|"+t] = append(passes[r.Repo+"|"+t], pass{workflowID(r), end(r)})
		}
	}
	var out []Candidate
	for _, g := range byWorkflow(in.Runs) {
		var hits []ci.HistoryRun
		cost := map[string]float64{}
		for _, r := range g {
			if !isRelease(r) {
				continue
			}
			m := testMinutes(r)
			if m <= 0 {
				continue
			}
			for _, p := range passes[r.Repo+"|"+r.Run.HeadTreeID] {
				if p.wf != workflowID(r) && !p.end.After(r.Created()) {
					hits = append(hits, r)
					cost[r.Run.ID] = m
					break
				}
			}
		}
		if len(hits) < releaseTestsMin {
			continue
		}
		ev := evidenceOf(hits, func(h ci.HistoryRun) float64 { return cost[h.Run.ID] }, fmt.Sprintf("%d runs repeat the tests on a tree that passed in CI.", len(hits)))
		out = append(out, Candidate{Detector: d.id, Repo: g[0].Repo, Subject: workflowID(g[0]), Workflow: workflowName(g[0]),
			Title: workflowName(g[0]) + " runs the tests again", Severity: checks.SeverityMedium, Evidence: ev, Minutes30d: ev.Minutes, Fix: checks.FixWorkOrder})
	}
	return sortCandidates(out)
}

// -- fanOut

type fanOut struct{ meta }

func NewFanOut() Detector {
	return fanOut{meta{id: "fanOut", rule: "Runs started by repository_dispatch in other repos begin within 5 min after a run in this repo.", traits: Traits{}}}
}

// runningAt gives the newest run of rs that ran at most fanOutWindow before at. rs is in the order of the start.
func runningAt(rs []ci.HistoryRun, at, now time.Time) (ci.HistoryRun, bool) {
	i := sort.Search(len(rs), func(i int) bool { return rs[i].Created().After(at) }) - 1
	for n := 0; i >= 0 && n < 50 && at.Sub(rs[i].Created()) < 24*time.Hour; i, n = i-1, n+1 {
		limit := end(rs[i])
		if !completed(rs[i]) {
			limit = now
		}
		if !at.After(limit.Add(fanOutWindow)) {
			return rs[i], true
		}
	}
	return ci.HistoryRun{}, false
}

// sourceOf gives the newest run of another repo that can be the start of the dispatched run dr.
func sourceOf(dr ci.HistoryRun, repos []string, byRepo map[string][]ci.HistoryRun, now time.Time) (best ci.HistoryRun, found bool) {
	for _, repo := range repos {
		if repo == dr.Repo {
			continue
		}
		if r, ok := runningAt(byRepo[repo], dr.Created(), now); ok && (!found || r.Created().After(best.Created())) {
			best, found = r, true
		}
	}
	return best, found
}

func (d fanOut) Detect(in Input) []Candidate {
	byRepo := map[string][]ci.HistoryRun{}
	var repos []string
	for _, r := range in.Runs {
		if r.Run.Event == "repository_dispatch" {
			continue
		}
		if byRepo[r.Repo] == nil {
			repos = append(repos, r.Repo)
		}
		byRepo[r.Repo] = append(byRepo[r.Repo], r)
	}
	sort.Strings(repos)
	type pair struct{ source, target, wf, name string }
	hits := map[pair][]ci.HistoryRun{}
	var order []pair
	for _, dr := range in.Runs {
		if dr.Run.Event != "repository_dispatch" {
			continue
		}
		best, found := sourceOf(dr, repos, byRepo, in.Now)
		if !found {
			continue
		}
		p := pair{best.Repo, dr.Repo, workflowID(dr), workflowName(dr)}
		if hits[p] == nil {
			order = append(order, p)
		}
		hits[p] = append(hits[p], dr)
	}
	var out []Candidate
	for _, p := range order {
		runs := hits[p]
		if len(runs) < fanOutMin {
			continue
		}
		ev := evidenceOf(runs, ci.HistoryRun.Cost, fmt.Sprintf("%d runs of %s started within 5 min after a run in this repo. This can be correct.", len(runs), p.target))
		out = append(out, Candidate{Detector: d.id, Repo: p.source, Subject: p.target + " / " + p.wf, Workflow: p.name,
			Title: "Runs in this repo start " + p.name + " in " + p.target, Severity: checks.SeverityLow, Evidence: ev, Minutes30d: ev.Minutes, Fix: checks.FixItem})
	}
	return sortCandidates(out)
}

// -- flaky

type flaky struct{ meta }

func NewFlaky() Detector {
	return flaky{meta{id: "flaky", rule: "A workflow fails and then passes on the same commit, by a rerun or by a new run.", traits: Traits{Quiet: rateQuiet}}}
}

// attempt is one attempt of a run.
type attempt struct {
	ci.AttemptSummary
	run ci.HistoryRun
}

// failedBeforePass gives the failed attempts of the runs of one commit, when a later attempt passed.
func failedBeforePass(runs []ci.HistoryRun) []attempt {
	var seq []attempt
	for _, r := range runs {
		for _, a := range attemptsOf(r) {
			seq = append(seq, attempt{a, r})
		}
	}
	firstFail := slices.IndexFunc(seq, func(a attempt) bool { return failed(a.Conclusion) })
	if firstFail < 0 || !slices.ContainsFunc(seq[firstFail+1:], func(a attempt) bool { return a.Conclusion == "success" }) {
		return nil
	}
	return slices.DeleteFunc(seq, func(a attempt) bool { return !failed(a.Conclusion) })
}

func (d flaky) Detect(in Input) []Candidate {
	var out []Candidate
	for _, g := range byWorkflow(in.Runs) {
		bySHA := map[string][]ci.HistoryRun{}
		var order []string
		for _, r := range g {
			if !completed(r) || r.Run.HeadSha == "" {
				continue
			}
			k := r.Run.HeadSha + "|" + r.Run.Event
			if bySHA[k] == nil {
				order = append(order, k)
			}
			bySHA[k] = append(bySHA[k], r)
		}
		var hits []ci.HistoryRun
		cost := map[string]float64{}
		for _, k := range order {
			for _, a := range failedBeforePass(bySHA[k]) {
				if _, ok := cost[a.run.Run.ID]; !ok {
					hits = append(hits, a.run)
				}
				cost[a.run.Run.ID] += a.Minutes
			}
		}
		if len(order) == 0 || shaCount(hits) < flakyMin {
			continue
		}
		ev := evidenceOf(hits, func(h ci.HistoryRun) float64 { return cost[h.Run.ID] }, fmt.Sprintf("Commits that failed first and passed later: %d.", shaCount(hits)))
		out = append(out, Candidate{Detector: d.id, Repo: g[0].Repo, Subject: workflowID(g[0]), Workflow: workflowName(g[0]),
			Title: workflowName(g[0]) + " is flaky", Severity: checks.SeverityMedium, Evidence: ev, Minutes30d: ev.Minutes, Fix: checks.FixItem})
	}
	return sortCandidates(out)
}

func shaCount(runs []ci.HistoryRun) int {
	seen := map[string]bool{}
	for _, r := range runs {
		seen[r.Run.HeadSha] = true
	}
	return len(seen)
}

// -- reruns

type reruns struct{ meta }

func NewReruns() Detector {
	return reruns{meta{id: "reruns", rule: "More than 10% of the runs of a workflow are reruns.", traits: Traits{Quiet: rateQuiet}}}
}

func (d reruns) Detect(in Input) []Candidate {
	var out []Candidate
	for _, g := range byWorkflow(in.Runs) {
		var done, again []ci.HistoryRun
		for _, r := range g {
			if !completed(r) {
				continue
			}
			done = append(done, r)
			if r.Run.Attempt > 1 {
				again = append(again, r)
			}
		}
		if len(done) < rerunsMinRuns || len(again) == 0 {
			continue
		}
		share := float64(len(again)) / float64(len(done))
		if share <= rerunsShare {
			continue
		}
		sev := checks.SeverityLow
		if share > rerunsMedium {
			sev = checks.SeverityMedium
		}
		ev := evidenceOf(again, extraMinutes, fmt.Sprintf("%d of %d runs (%.0f%%) ran again.", len(again), len(done), share*100))
		out = append(out, Candidate{Detector: d.id, Repo: g[0].Repo, Subject: workflowID(g[0]), Workflow: workflowName(g[0]),
			Title: workflowName(g[0]) + " runs again often", Severity: sev, Evidence: ev, Minutes30d: ev.Minutes, Fix: checks.FixItem})
	}
	return sortCandidates(out)
}

// -- pushBeforePass

type pushBeforePass struct{ meta }

func NewPushBeforePass() Detector {
	return pushBeforePass{meta{id: "pushBeforePass", rule: "A push has no local pass of its tree and the CI run fails. Without a ledger: more than 30% of the push runs fail.",
		traits: Traits{Quiet: rateQuiet}}}
}

func (d pushBeforePass) Detect(in Input) []Candidate {
	since := in.Now.AddDate(0, 0, -max(in.Days, 1))
	return sortCandidates(append(d.ofLedger(in, since), d.ofShare(in, since)...))
}

// ofLedger gives the candidates of the repos that the ledger knows.
func (d pushBeforePass) ofLedger(in Input, since time.Time) []Candidate {
	bySHA := map[string][]ci.HistoryRun{}
	var repos []string
	for _, r := range in.Runs {
		if bySHA[r.Repo+"|"+r.Run.HeadSha] == nil && !slices.Contains(repos, r.Repo) {
			repos = append(repos, r.Repo)
		}
		bySHA[r.Repo+"|"+r.Run.HeadSha] = append(bySHA[r.Repo+"|"+r.Run.HeadSha], r)
	}
	sort.Strings(repos)
	var out []Candidate
	for _, repo := range repos {
		if c, ok := d.withLedger(in, repo, since, bySHA); ok {
			out = append(out, c...)
		}
	}
	return out
}

// ofShare gives the candidates of the other repos, from the share of the push runs that fail.
func (d pushBeforePass) ofShare(in Input, since time.Time) []Candidate {
	var out []Candidate
	for _, g := range byWorkflow(in.Runs) {
		if in.Ledger != nil && ledgerKnows(in, g[0].Repo, since) {
			continue
		}
		var pushes, bad []ci.HistoryRun
		for _, r := range g {
			if r.Run.Event == "push" && completed(r) {
				pushes = append(pushes, r)
				if failed(r.Run.Conclusion) {
					bad = append(bad, r)
				}
			}
		}
		if len(pushes) < pushMinRuns || len(bad) < pushBeforeMin {
			continue
		}
		share := float64(len(bad)) / float64(len(pushes))
		if share <= pushFailShare {
			continue
		}
		ev := evidenceOf(bad, ci.HistoryRun.Cost, fmt.Sprintf("No ledger: %d of %d push runs (%.0f%%) failed.", len(bad), len(pushes), share*100))
		out = append(out, Candidate{Detector: d.id, Repo: g[0].Repo, Subject: workflowID(g[0]), Workflow: workflowName(g[0]),
			Title: workflowName(g[0]) + " fails on many pushes", Severity: checks.SeverityMedium, Evidence: ev, Minutes30d: ev.Minutes, Fix: checks.FixItem})
	}
	return out
}

// ledgerKnows tells if the ledger has pushes for the repo.
func ledgerKnows(in Input, repo string, since time.Time) bool {
	_, err := in.Ledger.Pushes(repo, since)
	return err == nil
}

func (d pushBeforePass) withLedger(in Input, repo string, since time.Time, bySHA map[string][]ci.HistoryRun) ([]Candidate, bool) {
	if in.Ledger == nil {
		return nil, false
	}
	pushes, err := in.Ledger.Pushes(repo, since)
	if err != nil {
		return nil, false
	}
	var hits []ci.HistoryRun
	seen := map[string]bool{}
	for _, p := range pushes {
		passed, err := in.Ledger.PassedTree(repo, p.Tree, p.At)
		if err != nil || passed {
			continue
		}
		for _, r := range bySHA[repo+"|"+p.SHA] {
			if r.Run.Event == "push" && completed(r) && failed(r.Run.Conclusion) && !seen[r.Run.ID] {
				seen[r.Run.ID] = true
				hits = append(hits, r)
			}
		}
	}
	if len(hits) < pushBeforeMin {
		return nil, true
	}
	ev := evidenceOf(hits, ci.HistoryRun.Cost, fmt.Sprintf("%d pushes had no local pass and the CI run failed.", len(hits)))
	return []Candidate{{Detector: d.id, Repo: repo, Subject: "pushes", Title: "Pushes fail in CI with no local pass", Severity: checks.SeverityMedium,
		Evidence: ev, Minutes30d: ev.Minutes, Fix: checks.FixItem}}, true
}

// -- machineSetup

type machineSetup struct{ meta }

func NewMachineSetup() Detector {
	return machineSetup{meta{id: "machineSetup", rule: "A build folder is in a Syncthing folder or in a folder that Spotlight indexes.", traits: Traits{PerRun: true, Global: true}}}
}

// MachineRepo is the repo name of the findings of a machine.
func MachineRepo(machine string) string { return "machine:" + machine }

func under(p, base string) bool {
	p, base = path.Clean(filepath.ToSlash(p)), path.Clean(filepath.ToSlash(base))
	return p == base || strings.HasPrefix(p, strings.TrimSuffix(base, "/")+"/")
}

func (d machineSetup) Detect(in Input) []Candidate {
	var out []Candidate
	for _, m := range in.Machines {
		for _, dir := range m.BuildDirs {
			for _, c := range []struct {
				kind, what string
				roots      []string
			}{{"syncthing", "a Syncthing folder", m.Synced}, {"spotlight", "a folder that Spotlight indexes", m.Indexed}} {
				for _, root := range c.roots {
					if !under(dir, root) {
						continue
					}
					out = append(out, Candidate{Detector: d.id, Repo: MachineRepo(m.Machine), Subject: c.kind + ":" + dir,
						Title: fmt.Sprintf("Build folder %s is in %s on %s", dir, c.what, m.Machine), Severity: checks.SeverityMedium,
						Evidence: checks.VerifyEvidence{Count: 1, Note: "The folder " + root + " holds the build folder."}, Fix: checks.FixItem})
					break
				}
			}
		}
	}
	return sortCandidates(out)
}

// -- mapError

type mapError struct{ meta }

func NewMapError() Detector {
	return mapError{meta{id: "mapError", rule: "A test failed while its test map said that the change does not affect it.", traits: Traits{PerRun: true, Global: true}}}
}

func (d mapError) Detect(in Input) []Candidate {
	type key struct{ repo, test string }
	by := map[key][]MapError{}
	var order []key
	for _, e := range in.MapErrors {
		k := key{e.Repo, e.Test}
		if by[k] == nil {
			order = append(order, k)
		}
		by[k] = append(by[k], e)
	}
	var out []Candidate
	for _, k := range order {
		es := by[k]
		ev := checks.VerifyEvidence{Count: len(es), Note: fmt.Sprintf("The map said not affected %d times and the test failed.", len(es))}
		for _, e := range es[:min(len(es), maxEvidenceRuns)] {
			r := checks.VerifyEvidenceRun{URL: e.URL, Minutes: round1(e.Minutes)}
			if !e.At.IsZero() {
				at := e.At
				r.At = &at
			}
			ev.Runs = append(ev.Runs, r)
		}
		for _, e := range es {
			ev.Minutes += e.Minutes
		}
		ev.Minutes = round1(ev.Minutes)
		out = append(out, Candidate{Detector: d.id, Repo: k.repo, Subject: k.test, Title: "Test " + k.test + " failed while the map said not affected",
			Severity: checks.SeverityHigh, Evidence: ev, Minutes30d: ev.Minutes, Fix: checks.FixMapChange})
	}
	return sortCandidates(out)
}

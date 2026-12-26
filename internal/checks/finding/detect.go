// Package finding finds CI waste on the home daemon (OVERSIRE-638). Detectors are pure functions of the CI history, the
// local git facts and the Verify ledger. The store keeps the findings. The runner runs the detectors each hour.
package finding

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
)

// Candidate is what a detector sees. The store makes a finding of it.
type Candidate struct {
	Detector, Repo, Subject, Title string
	Workflow, Rule                 string
	Severity                       checks.VerifySeverity
	Evidence                       checks.VerifyEvidence
	Minutes30d                     float64
	Fix                            checks.VerifyFixKind
}

// Key is the dedupe key of the finding of the candidate.
func (c Candidate) Key() string { return Key(c.Detector, c.Repo, c.Subject) }

// Detector finds one kind of waste. Detect is a pure function of the input and gives the same candidates for the same input.
type Detector interface {
	ID() string
	// Rule is the one-line rule text for the Detector row of the UI.
	Rule() string
	Detect(in Input) []Candidate
}

// Traits tell the runner how to apply a detector. A detector without traits is a rate detector over the CI history: it runs
// only for a repo with enough history.
type Traits struct {
	// PerRun is true when one run is enough evidence. The detector runs for a repo with a short history.
	PerRun bool
	// Global is true when the detector has no CI history input (machine facts, map errors). Its repo names are its own.
	Global bool
	// Quiet is the time with no evidence after which the runner marks the finding fixed. Zero: at once.
	Quiet time.Duration
}

// Shaped is a detector with traits.
type Shaped interface{ Traits() Traits }

// TraitsOf gives the traits of a detector.
func TraitsOf(d Detector) Traits {
	if s, ok := d.(Shaped); ok {
		return s.Traits()
	}
	return Traits{}
}

// Input is all that the detectors read.
type Input struct {
	Now  time.Time
	Days int
	// Runs are the runs of the window, oldest first, with their jobs.
	Runs      []ci.HistoryRun
	Ledger    LedgerView
	Workflows WorkflowFacts
	Machines  []MachineFacts
	MapErrors []MapError
	// Covered is the first day with a final history doc, for each repo.
	Covered map[string]time.Time
}

// ErrNoLedger is the answer of a ledger that is not there. A detector then uses its fallback.
var ErrNoLedger = errors.New("finding: no Verify ledger")

// Push is a push of a branch that a daemon saw in the reflogs.
type Push struct {
	Repo, Branch, SHA, Tree string
	At                      time.Time
}

// LedgerView is the read side of the Verify ledger (T2) and of the git reflogs.
type LedgerView interface {
	// PassedTree tells if a local pass of the tree is in the ledger from before the time.
	PassedTree(repo, tree string, before time.Time) (bool, error)
	Pushes(repo string, since time.Time) ([]Push, error)
}

// NoLedger is the ledger of a daemon that has no Verify ledger yet.
type NoLedger struct{}

func (NoLedger) PassedTree(string, string, time.Time) (bool, error) { return false, ErrNoLedger }
func (NoLedger) Pushes(string, time.Time) ([]Push, error)           { return nil, ErrNoLedger }

// WorkflowFacts reads a workflow file of the default branch of a local checkout.
type WorkflowFacts interface {
	// File gives the text of the file. ok is false when no checkout of the repo has the file.
	File(repo, path string) (text string, ok bool)
}

// NoWorkflows is the facts of a daemon with no checkouts.
type NoWorkflows struct{}

func (NoWorkflows) File(string, string) (string, bool) { return "", false }

// MachineFacts are the folders of one machine that the setup detector reads. Each path is absolute.
type MachineFacts struct {
	Machine   string
	BuildDirs []string
	Synced    []string // the folders that Syncthing shares
	Indexed   []string // the folders that Spotlight indexes
}

// MapError is a test that failed while its map said "not affected" (the test map of OVERSIRE-637).
type MapError struct {
	Repo, Test, URL string
	At              time.Time
	Minutes         float64
}

// Key is the dedupe key of a finding.
func Key(detector, repo, subject string) string { return detector + "|" + repo + "|" + subject }

// maxEvidenceRuns is the number of runs that a finding lists.
const maxEvidenceRuns = 10

// evidenceOf builds the evidence of runs. cost gives the minutes of a run. The longest runs come first.
func evidenceOf(runs []ci.HistoryRun, cost func(ci.HistoryRun) float64, note string) checks.VerifyEvidence {
	type item struct {
		run     ci.HistoryRun
		minutes float64
	}
	items := make([]item, len(runs))
	var total float64
	for i, r := range runs {
		items[i] = item{r, cost(r)}
		total += items[i].minutes
	}
	slices.SortStableFunc(items, func(a, b item) int {
		switch {
		case a.minutes > b.minutes:
			return -1
		case a.minutes < b.minutes:
			return 1
		}
		return strings.Compare(a.run.Run.ID, b.run.Run.ID)
	})
	ev := checks.VerifyEvidence{Minutes: round1(total), Count: len(runs), Note: note}
	for _, it := range items[:min(len(items), maxEvidenceRuns)] {
		er := checks.VerifyEvidenceRun{URL: it.run.Run.URL, Minutes: round1(it.minutes), ID: it.run.Run.ID, Number: it.run.Run.Number, Attempt: max(it.run.Run.Attempt, 1)}
		if at := it.run.Created(); !at.IsZero() {
			er.At = &at
		}
		ev.Runs = append(ev.Runs, er)
	}
	return ev
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }

// workflowID is the path of the workflow file, else its name.
func workflowID(h ci.HistoryRun) string {
	if h.Run.WorkflowPath != "" {
		return h.Run.WorkflowPath
	}
	return workflowName(h)
}

func workflowName(h ci.HistoryRun) string {
	if h.Run.WorkflowName != "" {
		return h.Run.WorkflowName
	}
	return h.Run.Name
}

// byWorkflow groups the runs by repo and workflow, in the order of the first run.
func byWorkflow(runs []ci.HistoryRun) [][]ci.HistoryRun {
	idx := map[string]int{}
	var out [][]ci.HistoryRun
	for _, r := range runs {
		k := r.Repo + "|" + workflowID(r)
		i, ok := idx[k]
		if !ok {
			i = len(out)
			idx[k] = i
			out = append(out, nil)
		}
		out[i] = append(out[i], r)
	}
	return out
}

func completed(h ci.HistoryRun) bool { return h.Run.Status == "completed" }

// end is the time a completed run ended.
func end(h ci.HistoryRun) time.Time {
	t := h.Run.UpdatedAt
	return parse(t)
}

func parse(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// start is the time a run started, else the time it was created.
func start(h ci.HistoryRun) time.Time {
	if t := parse(h.Run.StartedAt); !t.IsZero() {
		return t
	}
	return h.Created()
}

func isDefaultBranch(b string) bool { return b == "main" || b == "master" }

// sortCandidates puts the candidates in a fixed order.
func sortCandidates(cs []Candidate) []Candidate {
	slices.SortFunc(cs, func(a, b Candidate) int { return strings.Compare(a.Key(), b.Key()) })
	return cs
}

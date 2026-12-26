package finding

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
)

var t0 = time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)

// spec is one run of a test history. The times are minutes after t0.
type spec struct {
	repo, wf, event, branch, sha, tree, result string
	at, minutes                                float64
	attempt                                    int
	steps                                      []string
}

var seq int

func at(min float64) string {
	return t0.Add(time.Duration(min * float64(time.Minute))).Format(time.RFC3339)
}

func (s spec) run() ci.HistoryRun {
	seq++
	if s.repo == "" {
		s.repo = "acme/app"
	}
	if s.wf == "" {
		s.wf = "CI"
	}
	if s.event == "" {
		s.event = "push"
	}
	if s.branch == "" {
		s.branch = "main"
	}
	if s.result == "" {
		s.result = "success"
	}
	if s.sha == "" {
		s.sha = fmt.Sprintf("sha%d", seq)
	}
	if s.tree == "" {
		s.tree = "tree" + s.sha
	}
	h := ci.HistoryRun{Repo: s.repo, Run: checks.CIRun{
		ID: fmt.Sprint(1000 + seq), Number: seq, Name: s.wf, WorkflowName: s.wf, WorkflowPath: ".github/workflows/" + strings.ToLower(s.wf) + ".yml",
		Status: "completed", Conclusion: s.result, HeadBranch: s.branch, HeadSha: s.sha, HeadTreeID: s.tree, Event: s.event,
		URL: "https://example.test/run/" + fmt.Sprint(seq), CreatedAt: at(s.at), StartedAt: at(s.at), UpdatedAt: at(s.at + s.minutes), Attempt: s.attempt,
	}}
	if len(s.steps) > 0 {
		j := checks.CIJob{ID: fmt.Sprint("j", seq), Name: "build", Status: "completed", Conclusion: s.result, StartedAt: at(s.at), CompletedAt: at(s.at + s.minutes), Attempt: 1}
		per := s.minutes / float64(len(s.steps))
		for i, n := range s.steps {
			j.Steps = append(j.Steps, checks.CIStep{Name: n, StartedAt: at(s.at + float64(i)*per), CompletedAt: at(s.at + float64(i+1)*per)})
		}
		h.Jobs = []checks.CIJob{j}
	}
	return h
}

func history(specs ...spec) []ci.HistoryRun {
	var out []ci.HistoryRun
	for _, s := range specs {
		out = append(out, s.run())
	}
	return out
}

func input(runs []ci.HistoryRun) Input {
	return Input{Now: t0.AddDate(0, 0, 20), Days: 30, Runs: runs}
}

type files map[string]string

func (f files) File(_, path string) (string, bool) { s, ok := f[path]; return s, ok }

func only(t *testing.T, cs []Candidate) Candidate {
	t.Helper()
	if len(cs) != 1 {
		t.Fatalf("got %d candidates, want 1: %+v", len(cs), cs)
	}
	return cs[0]
}

func TestPassedInputs(t *testing.T) {
	runs := history(spec{tree: "T", at: 0, minutes: 30}, spec{tree: "T", at: 40, minutes: 30}, spec{tree: "T", at: 80, minutes: 30}, spec{tree: "T", at: 120, minutes: 30})
	c := only(t, NewPassedInputs().Detect(input(runs)))
	if c.Subject != ".github/workflows/ci.yml" || c.Evidence.Count != 3 || c.Minutes30d != 90 || c.Severity != checks.SeverityHigh {
		t.Fatalf("got %+v", c)
	}
	other := history(spec{at: 0, minutes: 30}, spec{at: 40, minutes: 30}, spec{at: 80, minutes: 30}, spec{at: 120, minutes: 30})
	if cs := NewPassedInputs().Detect(input(other)); len(cs) != 0 {
		t.Fatalf("different trees gave %+v", cs)
	}
	sched := history(spec{tree: "T", at: 0}, spec{tree: "T", at: 40, event: "schedule"}, spec{tree: "T", at: 80, event: "schedule"}, spec{tree: "T", at: 90, event: "schedule"})
	if cs := NewPassedInputs().Detect(input(sched)); len(cs) != 0 {
		t.Fatalf("schedule runs gave %+v", cs)
	}
}

type ledger struct{ passed map[string]bool }

func (l ledger) PassedTree(_, tree string, _ time.Time) (bool, error) { return l.passed[tree], nil }
func (ledger) Pushes(string, time.Time) ([]Push, error)               { return nil, nil }

func TestPassedInputsUsesLedger(t *testing.T) {
	runs := history(spec{tree: "A", at: 0}, spec{tree: "B", at: 10}, spec{tree: "C", at: 20})
	in := input(runs)
	in.Ledger = ledger{passed: map[string]bool{"A": true, "B": true, "C": true}}
	c := only(t, NewPassedInputs().Detect(in))
	if !strings.Contains(c.Evidence.Note, "3 trees passed on a local run") {
		t.Fatalf("note %q", c.Evidence.Note)
	}
	in.Ledger = NoLedger{}
	if cs := NewPassedInputs().Detect(in); len(cs) != 0 {
		t.Fatalf("no ledger gave %+v", cs)
	}
}

func TestDoubleTrigger(t *testing.T) {
	var specs []spec
	for _, sha := range []string{"a", "b"} {
		specs = append(specs, spec{sha: sha, event: "push", at: 0, minutes: 10}, spec{sha: sha, event: "pull_request", at: 0, minutes: 12, branch: "feat"})
	}
	c := only(t, NewDoubleTrigger().Detect(input(history(specs...))))
	if c.Evidence.Count != 2 || c.Minutes30d != 20 {
		t.Fatalf("got %+v", c)
	}
	single := history(spec{sha: "a", event: "push"}, spec{sha: "b", event: "pull_request"}, spec{sha: "c", event: "push"})
	if cs := NewDoubleTrigger().Detect(input(single)); len(cs) != 0 {
		t.Fatalf("one trigger gave %+v", cs)
	}
}

func TestStaleRuns(t *testing.T) {
	var specs []spec
	for i := 0; i < 4; i++ {
		specs = append(specs, spec{branch: "feat", at: float64(i * 5), minutes: 20})
	}
	in := input(history(specs...))
	c := only(t, NewStaleRuns().Detect(in))
	if c.Evidence.Count != 3 || c.Minutes30d != 45 || !strings.Contains(c.Evidence.Note, "Concurrency not checked") {
		t.Fatalf("got %+v", c)
	}
	in.Workflows = files{".github/workflows/ci.yml": "concurrency:\n  group: x"}
	if cs := NewStaleRuns().Detect(in); len(cs) != 0 {
		t.Fatalf("a concurrency group gave %+v", cs)
	}
	var serial []spec
	for i := 0; i < 4; i++ {
		serial = append(serial, spec{branch: "feat", at: float64(i * 30), minutes: 20})
	}
	if cs := NewStaleRuns().Detect(input(history(serial...))); len(cs) != 0 {
		t.Fatalf("serial runs gave %+v", cs)
	}
}

func TestNoTimeout(t *testing.T) {
	runs := history(spec{wf: "Release", at: 0, minutes: 5}, spec{wf: "Release", at: 10, minutes: 5}, spec{wf: "Release", at: 20, minutes: 5}, spec{wf: "Release", at: 30, minutes: 600})
	in := input(runs)
	c := only(t, NewNoTimeout().Detect(in))
	if c.Evidence.Count != 1 || c.Severity != checks.SeverityHigh || !strings.Contains(c.Evidence.Note, "Limit not checked") {
		t.Fatalf("got %+v", c)
	}
	in.Workflows = files{".github/workflows/release.yml": "jobs:\n  a:\n    timeout-minutes: 30"}
	if cs := NewNoTimeout().Detect(in); len(cs) != 0 {
		t.Fatalf("a timeout gave %+v", cs)
	}
	in.Workflows = files{".github/workflows/release.yml": "jobs: {}"}
	c = only(t, NewNoTimeout().Detect(in))
	if strings.Contains(c.Evidence.Note, "not checked") {
		t.Fatalf("note %q", c.Evidence.Note)
	}
	few := history(spec{at: 0, minutes: 5}, spec{at: 10, minutes: 500})
	if cs := NewNoTimeout().Detect(input(few)); len(cs) != 0 {
		t.Fatalf("two runs gave %+v", cs)
	}
}

func TestColdBuild(t *testing.T) {
	var cold, warm []spec
	for i := 0; i < 3; i++ {
		cold = append(cold, spec{at: float64(i * 30), minutes: 15, steps: []string{"Checkout", "Build"}})
		warm = append(warm, spec{at: float64(i * 30), minutes: 15, steps: []string{"Checkout", "Restore cache", "Build"}})
	}
	c := only(t, NewColdBuild().Detect(input(history(cold...))))
	if c.Subject != ".github/workflows/ci.yml#build" || c.Evidence.Count != 3 || c.Severity != checks.SeverityLow {
		t.Fatalf("got %+v", c)
	}
	if cs := NewColdBuild().Detect(input(history(warm...))); len(cs) != 0 {
		t.Fatalf("a cache step gave %+v", cs)
	}
}

func TestReleaseTestsAgain(t *testing.T) {
	var specs []spec
	for _, tree := range []string{"A", "B"} {
		specs = append(specs, spec{wf: "CI", tree: tree, at: 0, minutes: 10},
			spec{wf: "Release", tree: tree, at: 30, minutes: 15, steps: []string{"Run tests", "Publish"}})
	}
	runs := history(specs...)
	for i := range runs {
		runs[i].Run.Event = "push"
	}
	c := only(t, NewReleaseTestsAgain().Detect(input(runs)))
	if c.Subject != ".github/workflows/release.yml" || c.Evidence.Count != 2 {
		t.Fatalf("got %+v", c)
	}
	fresh := history(spec{wf: "CI", tree: "A", at: 0}, spec{wf: "Release", tree: "X", at: 30, steps: []string{"Run tests"}}, spec{wf: "Release", tree: "Y", at: 60, steps: []string{"Run tests"}})
	if cs := NewReleaseTestsAgain().Detect(input(fresh)); len(cs) != 0 {
		t.Fatalf("new trees gave %+v", cs)
	}
}

func TestFanOut(t *testing.T) {
	var specs []spec
	for i := 0; i < 3; i++ {
		base := float64(i * 60)
		specs = append(specs, spec{repo: "acme/app", at: base, minutes: 10}, spec{repo: "acme/pro", wf: "Sync", event: "repository_dispatch", at: base + 12, minutes: 5})
	}
	c := only(t, NewFanOut().Detect(input(history(specs...))))
	if c.Repo != "acme/app" || !strings.HasPrefix(c.Subject, "acme/pro / ") || c.Severity != checks.SeverityLow || c.Evidence.Count != 3 {
		t.Fatalf("got %+v", c)
	}
	var far []spec
	for i := 0; i < 3; i++ {
		base := float64(i * 60)
		far = append(far, spec{repo: "acme/app", at: base, minutes: 10}, spec{repo: "acme/pro", wf: "Sync", event: "repository_dispatch", at: base + 40, minutes: 5})
	}
	if cs := NewFanOut().Detect(input(history(far...))); len(cs) != 0 {
		t.Fatalf("late runs gave %+v", cs)
	}
}

func TestFlaky(t *testing.T) {
	var specs []spec
	for i := 0; i < 3; i++ {
		sha := fmt.Sprint("f", i)
		specs = append(specs, spec{sha: sha, at: float64(i * 60), minutes: 10, result: "failure"}, spec{sha: sha, at: float64(i*60 + 15), minutes: 10})
	}
	c := only(t, NewFlaky().Detect(input(history(specs...))))
	if c.Evidence.Count != 3 || c.Minutes30d != 30 {
		t.Fatalf("got %+v", c)
	}
	steady := history(spec{sha: "a", result: "failure"}, spec{sha: "b", result: "failure"}, spec{sha: "c", result: "failure"}, spec{sha: "d"})
	if cs := NewFlaky().Detect(input(steady)); len(cs) != 0 {
		t.Fatalf("real failures gave %+v", cs)
	}
}

func TestFlakyCountsRerunAttempts(t *testing.T) {
	var specs []spec
	for i := 0; i < 3; i++ {
		specs = append(specs, spec{sha: fmt.Sprint("r", i), at: float64(i * 60), minutes: 10, attempt: 2})
	}
	c := only(t, NewFlaky().Detect(input(history(specs...))))
	if c.Evidence.Count != 3 {
		t.Fatalf("got %+v", c)
	}
}

func TestReruns(t *testing.T) {
	var specs []spec
	for i := 0; i < 20; i++ {
		s := spec{at: float64(i * 30), minutes: 10}
		if i < 4 {
			s.attempt = 2
		}
		specs = append(specs, s)
	}
	c := only(t, NewReruns().Detect(input(history(specs...))))
	if c.Evidence.Count != 4 || c.Severity != checks.SeverityLow {
		t.Fatalf("got %+v", c)
	}
	specs[0].attempt, specs[1].attempt, specs[2].attempt, specs[3].attempt = 0, 0, 0, 2
	if cs := NewReruns().Detect(input(history(specs...))); len(cs) != 0 {
		t.Fatalf("5%% reruns gave %+v", cs)
	}
}

type pushLedger struct {
	pushes []Push
	passed map[string]bool
}

func (l pushLedger) PassedTree(_, tree string, _ time.Time) (bool, error) { return l.passed[tree], nil }
func (l pushLedger) Pushes(string, time.Time) ([]Push, error)             { return l.pushes, nil }

func TestPushBeforePassWithoutLedger(t *testing.T) {
	var specs []spec
	for i := 0; i < 10; i++ {
		s := spec{at: float64(i * 30), minutes: 10}
		if i < 4 {
			s.result = "failure"
		}
		specs = append(specs, s)
	}
	in := input(history(specs...))
	in.Ledger = NoLedger{}
	c := only(t, NewPushBeforePass().Detect(in))
	if c.Evidence.Count != 4 || !strings.Contains(c.Evidence.Note, "No ledger") {
		t.Fatalf("got %+v", c)
	}
	specs[3].result = "success"
	in = input(history(specs...))
	if cs := NewPushBeforePass().Detect(in); len(cs) != 0 {
		t.Fatalf("30%% failures gave %+v", cs)
	}
}

func TestPushBeforePassWithLedger(t *testing.T) {
	var specs []spec
	var l pushLedger
	l.passed = map[string]bool{}
	for i := 0; i < 4; i++ {
		s := spec{sha: fmt.Sprint("p", i), at: float64(i * 30), minutes: 10, result: "failure"}
		specs = append(specs, s)
		l.pushes = append(l.pushes, Push{SHA: s.sha, Tree: "tree" + s.sha, At: t0.Add(time.Duration(i*30) * time.Minute)})
	}
	in := input(history(specs...))
	in.Ledger = l
	c := only(t, NewPushBeforePass().Detect(in))
	if c.Subject != "pushes" || c.Evidence.Count != 4 {
		t.Fatalf("got %+v", c)
	}
	for _, p := range l.pushes {
		l.passed[p.Tree] = true
	}
	in.Ledger = l
	if cs := NewPushBeforePass().Detect(in); len(cs) != 0 {
		t.Fatalf("local passes gave %+v", cs)
	}
}

func TestMachineSetup(t *testing.T) {
	in := Input{Machines: []MachineFacts{{Machine: "mbp", BuildDirs: []string{"/Users/a/Sync/app/.build", "/Users/a/Code/app/.build"},
		Synced: []string{"/Users/a/Sync"}, Indexed: []string{"/Users/a/Code"}}}}
	cs := NewMachineSetup().Detect(in)
	if len(cs) != 2 || cs[0].Repo != "machine:mbp" || cs[0].Subject != "spotlight:/Users/a/Code/app/.build" || cs[1].Subject != "syncthing:/Users/a/Sync/app/.build" {
		t.Fatalf("got %+v", cs)
	}
	clean := Input{Machines: []MachineFacts{{Machine: "mbp", BuildDirs: []string{"/Users/a/Code/app/.build"}, Synced: []string{"/Users/a/Sync"}}}}
	if cs := NewMachineSetup().Detect(clean); len(cs) != 0 {
		t.Fatalf("got %+v", cs)
	}
}

func TestMapError(t *testing.T) {
	in := Input{MapErrors: []MapError{{Repo: "acme/app", Test: "TestA", At: t0, Minutes: 2}, {Repo: "acme/app", Test: "TestA", At: t0, Minutes: 3}, {Repo: "acme/app", Test: "TestB", Minutes: 1}}}
	cs := NewMapError().Detect(in)
	if len(cs) != 2 || cs[0].Subject != "TestA" || cs[0].Evidence.Count != 2 || cs[0].Minutes30d != 5 || cs[0].Fix != checks.FixMapChange {
		t.Fatalf("got %+v", cs)
	}
	if cs := NewMapError().Detect(Input{}); len(cs) != 0 {
		t.Fatalf("got %+v", cs)
	}
}

func TestDetectorsAreDeterministic(t *testing.T) {
	var specs []spec
	for i := 0; i < 24; i++ {
		s := spec{at: float64(i * 7), minutes: float64(5 + i%9), branch: []string{"main", "feat"}[i%2], event: []string{"push", "pull_request"}[i%2], tree: fmt.Sprint("t", i%3)}
		if i%5 == 0 {
			s.result, s.attempt = "failure", 2
		}
		specs = append(specs, s)
	}
	in := input(history(specs...))
	for _, d := range Detectors() {
		first := d.Detect(in)
		for i := 0; i < 3; i++ {
			if again := d.Detect(in); !reflect.DeepEqual(first, again) {
				t.Fatalf("%s gave other candidates on run %d", d.ID(), i)
			}
		}
	}
}

func TestDetectorsHaveIDsAndRules(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range Detectors() {
		if d.ID() == "" || d.Rule() == "" || seen[d.ID()] {
			t.Fatalf("bad detector %q", d.ID())
		}
		seen[d.ID()] = true
	}
	if len(seen) != 12 {
		t.Fatalf("got %d detectors", len(seen))
	}
}

func TestNoLedgerError(t *testing.T) {
	if _, err := (NoLedger{}).PassedTree("", "", time.Time{}); !errors.Is(err, ErrNoLedger) {
		t.Fatal(err)
	}
}

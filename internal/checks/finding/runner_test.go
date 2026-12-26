package finding

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/core/event"
)

type fixedInput struct {
	runs    []ci.HistoryRun
	covered map[string]time.Time
	err     error
}

func (f *fixedInput) Input(_ context.Context, now time.Time) (Input, error) {
	return Input{Now: now, Days: 30, Runs: f.runs, Covered: f.covered}, f.err
}

type drafts struct{ rows []event.Draft }

func (d *drafts) AddSession(_ context.Context, _ string, e event.Draft) {
	d.rows = append(d.rows, e)
}

func (d *drafts) kinds() []string {
	var out []string
	for _, r := range d.rows {
		out = append(out, r.Kind)
	}
	return out
}

func slowRuns() []ci.HistoryRun {
	return history(spec{wf: "Release", at: 0, minutes: 5}, spec{wf: "Release", at: 10, minutes: 5}, spec{wf: "Release", at: 20, minutes: 5}, spec{wf: "Release", at: 30, minutes: 600})
}

func newRunner(t *testing.T, in InputSource, ds ...Detector) (*Runner, *Store, *clock, *drafts) {
	t.Helper()
	st, c := newStore(t)
	c.t = t0.AddDate(0, 0, 20)
	ev := &drafts{}
	return NewRunner(st, ds, in, ev, nil, c.now), st, c, ev
}

func once(t *testing.T, r *Runner) {
	t.Helper()
	_, err := r.Once(context.Background())
	must(t, err)
}

func TestRunnerWritesOpenedAndChangedEvents(t *testing.T) {
	in := &fixedInput{runs: slowRuns(), covered: map[string]time.Time{"acme/app": t0}}
	r, st, c, ev := newRunner(t, in, NewNoTimeout())
	var told []checks.VerifyFinding
	r.notify = func(f checks.VerifyFinding) { told = append(told, f) }
	rep, err := r.Once(context.Background())
	if err != nil || rep.Opened != 1 || rep.Candidates != 1 {
		t.Fatalf("first run: %+v %v", rep, err)
	}
	if got := ev.kinds(); len(got) != 1 || got[0] != checks.KindVerifyFindingOpened {
		t.Fatalf("events %v", got)
	}
	if ev.rows[0].ID == "" || ev.rows[0].Repo != "acme/app" || len(told) != 1 {
		t.Fatalf("row %+v told %d", ev.rows[0], len(told))
	}
	// A second run with the same input writes nothing new.
	c.add(time.Hour)
	if _, err := r.Once(context.Background()); err != nil || len(ev.rows) != 1 {
		t.Fatalf("second run: %v %v", err, ev.kinds())
	}
	// The slow run leaves the window.
	in.runs = history(spec{wf: "Release", at: 0, minutes: 5}, spec{wf: "Release", at: 10, minutes: 5}, spec{wf: "Release", at: 20, minutes: 5})
	c.add(time.Hour)
	rep, _ = r.Once(context.Background())
	if rep.Fixed != 1 || ev.kinds()[1] != checks.KindVerifyFindingChanged {
		t.Fatalf("fixed: %+v %v", rep, ev.kinds())
	}
	page, _ := st.List(Query{})
	if page.Findings[0].State != checks.FindingFixed || page.LastRun == nil {
		t.Fatalf("page %+v", page)
	}
	// The waste comes back.
	in.runs = slowRuns()
	c.add(time.Hour)
	rep, _ = r.Once(context.Background())
	if rep.Changed != 1 || len(ev.rows) != 3 || len(told) != 3 {
		t.Fatalf("reopen: %+v %v", rep, ev.kinds())
	}
	if page, _ = st.List(Query{}); page.Findings[0].State != checks.FindingOpen {
		t.Fatalf("state %s", page.Findings[0].State)
	}
}

func TestRunnerSkipsWhenNotHome(t *testing.T) {
	in := &fixedInput{runs: slowRuns(), covered: map[string]time.Time{"acme/app": t0}}
	r, st, _, ev := newRunner(t, in, NewNoTimeout())
	r.Home = func() bool { return false }
	rep, err := r.Once(context.Background())
	if err != nil || rep.Skipped == "" || len(ev.rows) != 0 {
		t.Fatalf("got %+v %v", rep, err)
	}
	if p, _ := st.List(Query{}); len(p.Findings) != 0 || p.LastRun != nil {
		t.Fatalf("page %+v", p)
	}
}

func TestShortHistoryGetsOnlyPerRunDetectors(t *testing.T) {
	var specs []spec
	for i := 0; i < 4; i++ {
		specs = append(specs, spec{wf: "Release", tree: "T", at: float64(i * 40), minutes: 5})
	}
	specs = append(specs, spec{wf: "Release", tree: "T", at: 200, minutes: 600})
	covered := map[string]time.Time{"acme/app": t0.AddDate(0, 0, 18)}
	in := &fixedInput{runs: history(specs...), covered: covered}
	r, st, c, _ := newRunner(t, in, NewPassedInputs(), NewNoTimeout())
	if _, err := r.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	p, _ := st.List(Query{})
	if len(p.Findings) != 1 || p.Findings[0].Detector != "noTimeout" {
		t.Fatalf("short history: %+v", p.Findings)
	}
	in.covered = map[string]time.Time{"acme/app": t0.AddDate(0, 0, 10)}
	c.add(time.Hour)
	if _, err := r.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p, _ = st.List(Query{}); len(p.Findings) != 2 {
		t.Fatalf("long history: %+v", p.Findings)
	}
}

func TestRunnerKeepsRateFindingThroughQuietTime(t *testing.T) {
	var specs []spec
	for i := 0; i < 3; i++ {
		sha := string(rune('a' + i))
		specs = append(specs, spec{sha: sha, at: float64(i * 60), minutes: 10, result: "failure"}, spec{sha: sha, at: float64(i*60 + 15), minutes: 10})
	}
	in := &fixedInput{runs: history(specs...), covered: map[string]time.Time{"acme/app": t0}}
	r, st, c, _ := newRunner(t, in, NewFlaky())
	once(t, r)
	// Only green runs now. The flaky finding stays for the quiet time.
	green := history(spec{at: 29 * 24 * 60, minutes: 5}, spec{at: 29*24*60 + 10, minutes: 5})
	in.runs = green
	c.t = t0.Add(29*24*time.Hour + time.Hour)
	st.now = c.now
	seed(t, st, Candidate{Detector: "flaky", Repo: "acme/app", Subject: ".github/workflows/ci.yml", Title: "x", Severity: checks.SeverityMedium})
	c.add(24 * time.Hour)
	rep, _ := r.Once(context.Background())
	if rep.Fixed != 0 {
		t.Fatalf("fixed inside the quiet time: %+v", rep)
	}
	c.add(3 * 24 * time.Hour)
	in.runs = history(spec{at: 33 * 24 * 60, minutes: 5})
	rep, _ = r.Once(context.Background())
	if rep.Fixed != 1 {
		t.Fatalf("not fixed after the quiet time: %+v", rep)
	}
}

func TestRunnerKeepsFindingWhenRepoHasNoRuns(t *testing.T) {
	in := &fixedInput{runs: slowRuns(), covered: map[string]time.Time{"acme/app": t0}}
	r, st, _, _ := newRunner(t, in, NewNoTimeout())
	once(t, r)
	in.runs = nil
	rep, _ := r.Once(context.Background())
	if p, _ := st.List(Query{}); rep.Fixed != 0 || p.Findings[0].State != checks.FindingNew {
		t.Fatalf("got %+v %+v", rep, p.Findings)
	}
}

func TestRunnerGlobalDetectorResolves(t *testing.T) {
	st, c := newStore(t)
	ev := &drafts{}
	facts := []MachineFacts{{Machine: "mbp", BuildDirs: []string{"/s/app/.build"}, Synced: []string{"/s"}}}
	in := &machineInput{facts: facts}
	r := NewRunner(st, []Detector{NewMachineSetup()}, in, ev, nil, c.now)
	once(t, r)
	in.facts = nil
	rep, _ := r.Once(context.Background())
	if rep.Fixed != 1 || len(ev.rows) != 2 {
		t.Fatalf("got %+v %v", rep, ev.kinds())
	}
}

type machineInput struct{ facts []MachineFacts }

func (m *machineInput) Input(_ context.Context, now time.Time) (Input, error) {
	return Input{Now: now, Machines: m.facts}, nil
}

func TestRunnerReturnsInputError(t *testing.T) {
	boom := errors.New("boom")
	r, _, _, ev := newRunner(t, &fixedInput{err: boom}, NewNoTimeout())
	if _, err := r.Once(context.Background()); !errors.Is(err, boom) || len(ev.rows) != 0 {
		t.Fatalf("got %v", err)
	}
}

func TestRunnerRunWaitsTwoMinutesThenEachHour(t *testing.T) {
	in := &fixedInput{runs: slowRuns(), covered: map[string]time.Time{"acme/app": t0}}
	r, _, _, ev := newRunner(t, in, NewNoTimeout())
	ctx, cancel := context.WithCancel(context.Background())
	var waits []time.Duration
	r.after = func(d time.Duration) <-chan time.Time {
		waits = append(waits, d)
		if len(waits) == 3 {
			cancel()
			return nil
		}
		ch := make(chan time.Time, 1)
		ch <- time.Time{}
		return ch
	}
	if err := r.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if len(waits) != 3 || waits[0] != 2*time.Minute || waits[1] != time.Hour || len(ev.rows) != 1 {
		t.Fatalf("waits %v rows %d", waits, len(ev.rows))
	}
}

func TestCandidateKeyAndTraits(t *testing.T) {
	if k := candidate("a").Key(); k != "noTimeout|acme/app|a" {
		t.Fatal(k)
	}
	if !TraitsOf(NewNoTimeout()).PerRun || TraitsOf(NewPassedInputs()).PerRun || !TraitsOf(NewMapError()).Global || TraitsOf(NewFlaky()).Quiet != 3*24*time.Hour {
		t.Fatal("traits")
	}
}

func TestInProgressBackAfterFix(t *testing.T) {
	in := &fixedInput{runs: slowRuns(), covered: map[string]time.Time{"acme/app": t0}}
	r, st, c, ev := newRunner(t, in, NewNoTimeout())
	ends := runEnds{}
	st.RunEnds = ends
	once(t, r)
	page, _ := st.List(Query{})
	f := page.Findings[0]
	var last time.Time
	for _, run := range f.Evidence.Runs {
		if run.At != nil && run.At.After(last) {
			last = *run.At
		}
	}
	if last.IsZero() {
		t.Fatal("the evidence has no run time")
	}
	setState(t, st, f.ID, checks.VerifyFindingPatch{State: checks.FindingInProgress, Item: "OVERSIRE-1", Run: "rb_1"}, "human")
	n := len(ev.rows)
	// The evidence run started 2 h after the end of the fix run: no change.
	ends["rb_1"] = last.Add(-2 * time.Hour)
	c.add(time.Hour)
	if rep, _ := r.Once(context.Background()); rep.Changed != 0 || len(ev.rows) != n {
		t.Fatalf("2 h: %+v %v", rep, ev.kinds())
	}
	if g, _, _ := st.Get(f.ID); g.State != checks.FindingInProgress {
		t.Fatalf("2 h: %s", g.State)
	}
	ends["rb_1"] = last.Add(-25 * time.Hour)
	c.add(time.Hour)
	rep, _ := r.Once(context.Background())
	g, _, _ := st.Get(f.ID)
	if rep.Changed != 1 || g.State != checks.FindingOpen || g.ChangedBy != checks.ByDetector || len(ev.rows) != n+1 {
		t.Fatalf("25 h: %+v %+v %v", rep, g, ev.kinds())
	}
	row := ev.rows[n]
	var p map[string]any
	must(t, json.Unmarshal(row.Payload, &p))
	if row.Kind != checks.KindVerifyFindingChanged || p["from"] != "inProgress" || p["to"] != "open" || p["reason"] != "The waste came back after the fix." {
		t.Fatalf("row %+v %v", row, p)
	}
}

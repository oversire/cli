package runbook

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/flow/runbook/runbooktest"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/vendors"
)

var t0 = time.Date(2026, 10, 29, 9, 0, 0, 0, time.UTC)

type rig struct {
	e      *Engine
	l      *runbooktest.Launcher
	b      *runbooktest.Book
	c      *runbooktest.Clock
	dir    string
	mu     sync.Mutex
	frames []RunbookRun
}

func newRig(t *testing.T, dir string) *rig {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	b := runbooktest.NewBook()
	g := &rig{l: runbooktest.NewLauncher(b), b: b, c: runbooktest.NewClock(t0), dir: dir}
	g.e = g.reopen()
	return g
}

// reopen makes a new engine on the same folder, as a daemon restart does.
func (g *rig) reopen() *Engine {
	e := NewEngine(NewStore(g.dir), g.l, runbooktest.Picker("orca"), g.b, "mbp", func(_ context.Context, r RunbookRun) {
		g.mu.Lock()
		g.frames = append(g.frames, r)
		g.mu.Unlock()
	}, g.c.Now)
	e.grace = 0
	g.e = e
	return e
}

func (g *rig) frameCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.frames)
}

// run gives the run after the background launches end.
func (g *rig) run(t *testing.T, id string) RunbookRun {
	t.Helper()
	g.e.wg.Wait()
	r, ok := g.e.Get(id)
	if !ok {
		t.Fatalf("no run %s", id)
	}
	return r
}

func (g *rig) done(t *testing.T, id, step string, v Verdict, note string) RunbookRun {
	t.Helper()
	g.e.wg.Wait()
	if _, err := g.e.Done(context.Background(), id, step, StepDone{Verdict: v, Note: note}); err != nil {
		t.Fatalf("done %s: %v", step, err)
	}
	return g.run(t, id)
}

var item = session.ItemRef{Project: session.ProjectRef{Account: vendors.AccountID{Provider: "plane", ID: "ocral"}, ID: "p1", Key: "OVERSIRE"},
	ID: "i1", Key: "OVERSIRE-341", URL: "https://app.plane.so/ocral/browse/OVERSIRE-341/"}

var agents = map[string]session.AgentLaunch{
	"claude":     {CLI: "claude", Command: "claude -n OVERSIRE-341", Profile: "claude"},
	"claude-max": {CLI: "claude", Model: "claude-opus-5-5", Effort: "max", Profile: "claude-max"},
}

func prompt(s string) string { return s + " Then run {done} --verdict done." }

// small is implement, review (fix: fixes, rounds), fixes.
func small(rounds int) settings.Runbook {
	return settings.Runbook{ID: "small", Name: "Small", Steps: []settings.RunbookStep{
		{ID: "implement", Name: "Implement", Agent: "claude", Prompt: prompt("Implement {key}.")},
		{ID: "review", Name: "Review Implementation", Agent: "claude-max", Prompt: prompt("Review {key}, round {round}. Notes: {notes}."), Review: &settings.Review{Fix: "fixes", Rounds: rounds}},
		{ID: "fixes", Name: "Implement Fixes", Agent: "claude-max", Prompt: prompt("Fix {key}.")},
	}}
}

func linear() settings.Runbook {
	return settings.Runbook{ID: "two", Name: "Two", Steps: []settings.RunbookStep{
		{ID: "plan", Name: "Plan", Agent: "claude", Prompt: prompt("Plan {key}.")},
		{ID: "build", Name: "Build", Agent: "claude-max", Prompt: prompt("Build {key}.")},
	}}
}

func (g *rig) start(t *testing.T, b settings.Runbook) RunbookRun {
	t.Helper()
	return g.startFor(t, b, item.Key)
}

func (g *rig) startFor(t *testing.T, b settings.Runbook, key string) RunbookRun {
	t.Helper()
	it := item
	it.Key = key
	r, err := g.e.Start(context.Background(), RunbookStart{Item: it, Title: "Retry a sync", Repo: "/r/app", Runbook: b, Agents: agents})
	if err != nil {
		t.Fatal(err)
	}
	return g.run(t, r.ID)
}

// act does a control of a run that must succeed.
func act(t *testing.T, control func(context.Context, string) (RunbookRun, error), id string) {
	t.Helper()
	if _, err := control(context.Background(), id); err != nil {
		t.Fatal(err)
	}
}

func (g *rig) save(t *testing.T, r RunbookRun) {
	t.Helper()
	if err := g.e.store.Save(r); err != nil {
		t.Fatal(err)
	}
}

// trail is "step.round:state" for each step run.
func trail(r RunbookRun) string {
	var parts []string
	for _, s := range r.Steps {
		parts = append(parts, fmt.Sprintf("%s.%d:%s", s.Step, s.Round, s.State))
	}
	return strings.Join(parts, " ")
}

func expect(t *testing.T, r RunbookRun, state RunState, current, steps string) {
	t.Helper()
	if r.State != state || r.Current != current || trail(r) != steps {
		t.Fatalf("run %s current %q reason %q\nsteps %s\nwant  %s %q %s", r.State, r.Current, r.Reason, trail(r), state, current, steps)
	}
}

func kind(err error) app.Kind {
	var e *app.Refusal
	if errors.As(err, &e) {
		return e.Kind
	}
	return 0
}

func TestLinearRunToDone(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, linear())
	expect(t, r, RunRunning, "plan", "plan.1:working")
	if r.Machine != "mbp" || r.Runtime != "orca" || !strings.HasPrefix(r.ID, "rb_") || len(r.ID) != 11 {
		t.Fatalf("run %+v", r)
	}
	sr := r.Steps[0]
	if sr.DaemonSession != "pane-1" || sr.Terminal != "term-1" || sr.Session == nil || sr.Session.ID != "term-1" || sr.Started == nil {
		t.Fatalf("step run %+v", sr)
	}
	r = g.done(t, r.ID, "plan", VerdictDone, "3 sub-items.")
	expect(t, r, RunRunning, "build", "plan.1:done build.1:working")
	if r.Steps[0].Note != "3 sub-items." || r.Steps[0].Ended == nil {
		t.Fatalf("plan %+v", r.Steps[0])
	}
	if _, ok := g.e.RunEnd(r.ID); ok {
		t.Fatal("an open run has an end")
	}
	r = g.done(t, r.ID, "build", VerdictDone, "")
	expect(t, r, RunDone, "", "plan.1:done build.1:done")
	if end, ok := g.e.RunEnd(r.ID); !ok || !end.Equal(r.Updated) {
		t.Fatalf("end %v %v", end, ok)
	}
	if _, ok := g.e.RunEnd("rb_none"); ok {
		t.Fatal("an unknown run has an end")
	}
	if g.l.Count() != 2 || g.frameCount() < 3 {
		t.Fatalf("%d launches, %d frames", g.l.Count(), g.frameCount())
	}
	if _, err := g.e.Done(context.Background(), r.ID, "build", StepDone{Verdict: VerdictDone}); kind(err) != app.Conflict {
		t.Fatalf("done on a done run: %v", err)
	}
}

func TestLaunchRequest(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, small(1))
	req := g.l.Last()
	want := session.LaunchRequest{Repo: "/r/app", Item: &item, Agent: "claude", Command: "claude -n OVERSIRE-341", Profile: "claude",
		Title: "OVERSIRE-341 · 1 Implement", Key: "runbook:" + r.ID + ".implement.1",
		Prompt: "Implement OVERSIRE-341. Then run oversire step done --run " + r.ID + " --step implement --verdict done."}
	if req.Item == nil || *req.Item != item {
		t.Fatalf("item %+v", req.Item)
	}
	req.Item = want.Item
	if req.Tab != nil || req.WorkDir != "" {
		t.Fatalf("a workspace start has no tab fields: %+v", req)
	}
	if !reflect.DeepEqual(req, want) {
		t.Fatalf("request\n%+v\nwant\n%+v", req, want)
	}
	g.done(t, r.ID, "implement", VerdictDone, "Store first.")
	req = g.l.Last()
	if req.Agent != "claude" || req.Model != "claude-opus-5-5" || req.Effort != "max" || req.Profile != "claude-max" || req.Command != "" {
		t.Fatalf("agent fields %+v", req)
	}
	if req.Title != "OVERSIRE-341 · 2 Review Implementation" || !strings.Contains(req.Prompt, "round 1. Notes: Implement: Store first..") {
		t.Fatalf("review request %q %q", req.Title, req.Prompt)
	}
	g.done(t, r.ID, "review", VerdictGaps, "No test.")
	g.done(t, r.ID, "fixes", VerdictDone, "Added the test.")
	req = g.l.Last()
	if req.Title != "OVERSIRE-341 · 2 Review Implementation · r2" || req.Key != "runbook:"+r.ID+".review.2" ||
		!strings.Contains(req.Prompt, "round 2. Notes: Implement: Store first.; Review Implementation: No test.; Implement Fixes: Added the test..") {
		t.Fatalf("round 2 request %q %q %q", req.Title, req.Key, req.Prompt)
	}
}

// TestLaunchRequestInATab: a run with the place tab sends the tab and the group folder with each step,
// and the pane title is the runbook name, the step number and the item key.
func TestLaunchRequestInATab(t *testing.T) {
	g := newRig(t, "")
	tab := &session.LaunchTab{Key: "epic:e1", Title: "DIS · Discovery v0"}
	r, err := g.e.Start(context.Background(), RunbookStart{Item: item, Repo: "/r/app", Runbook: small(1), Agents: agents,
		Place: PlaceTab, Tab: tab, WorkDir: "/r/app/.wt/oversire-341"})
	if err != nil {
		t.Fatal(err)
	}
	r = g.run(t, r.ID)
	if r.Place != PlaceTab || r.Tab == nil || *r.Tab != *tab || r.WorkDir != "/r/app/.wt/oversire-341" {
		t.Fatalf("run place %q, tab %+v, workDir %q", r.Place, r.Tab, r.WorkDir)
	}
	req := g.l.Last()
	if req.Tab == nil || *req.Tab != *tab || req.WorkDir != "/r/app/.wt/oversire-341" || req.Title != "Small 1/3 · OVERSIRE-341" || req.Key != "runbook:"+r.ID+".implement.1" {
		t.Fatalf("request tab %+v, workDir %q, title %q", req.Tab, req.WorkDir, req.Title)
	}
	// The run owns its copy of the tab: a change of the start does not change the run.
	tab.Title = "changed"
	g.done(t, r.ID, "implement", VerdictDone, "")
	if req := g.l.Last(); req.Title != "Small 2/3 · OVERSIRE-341" || req.Tab == nil || req.Tab.Title != "DIS · Discovery v0" {
		t.Fatalf("review request title %q, tab %+v", req.Title, req.Tab)
	}
	g.done(t, r.ID, "review", VerdictGaps, "No test.")
	g.done(t, r.ID, "fixes", VerdictDone, "Added the test.")
	if req := g.l.Last(); req.Title != "Small 2/3 · OVERSIRE-341 · r2" || req.WorkDir != "/r/app/.wt/oversire-341" {
		t.Fatalf("round 2 request title %q, workDir %q", req.Title, req.WorkDir)
	}
	car := item
	car.Key = "CAR-146"
	ship := &RunbookRun{Item: car, Runbook: settings.Runbook{Name: "Ship", Steps: []settings.RunbookStep{{ID: "plan"}, {ID: "implement"}, {ID: "review"}, {ID: "release"}}}}
	if got := paneTitle(ship, "implement", 1); got != "Ship 2/4 · CAR-146" {
		t.Fatalf("pane title %q", got)
	}
	if got := paneTitle(ship, "implement", 3); got != "Ship 2/4 · CAR-146 · r3" {
		t.Fatalf("pane title %q", got)
	}
}

// TestTabStepSessionStopsWhenTheStepEnds: in tab mode the pane of a finished step closes, on the Orca runtime too.
func TestTabStepSessionStopsWhenTheStepEnds(t *testing.T) {
	g := newRig(t, "")
	r, err := g.e.Start(context.Background(), RunbookStart{Item: item, Repo: "/r/app", Runbook: linear(), Agents: agents,
		Place: PlaceTab, Tab: &session.LaunchTab{Key: "item:OVERSIRE-341", Title: "OVERSIRE-341"}})
	if err != nil {
		t.Fatal(err)
	}
	r = g.run(t, r.ID)
	r = g.done(t, r.ID, "plan", VerdictDone, "")
	expect(t, r, RunRunning, "build", "plan.1:done build.1:working")
	if len(g.l.Stops) != 1 || g.l.Stops[0].ID != "term-1" {
		t.Fatalf("stops %+v", g.l.Stops)
	}
	r = g.done(t, r.ID, "build", VerdictDone, "")
	expect(t, r, RunDone, "", "plan.1:done build.1:done")
	if len(g.l.Stops) != 2 || g.l.Stops[1].ID != "term-2" {
		t.Fatalf("stops %+v", g.l.Stops)
	}
	// A verdict on a step that is not live stops nothing.
	if _, err := g.e.Done(context.Background(), r.ID, "build", StepDone{Verdict: VerdictDone}); kind(err) != app.Conflict {
		t.Fatalf("done on a done run: %v", err)
	}
	if len(g.l.Stops) != 2 {
		t.Fatalf("stops %+v", g.l.Stops)
	}
}

func TestReviewPassSkipsTheFix(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, small(1))
	g.done(t, r.ID, "implement", VerdictDone, "")
	r = g.done(t, r.ID, "review", VerdictPass, "No gaps.")
	expect(t, r, RunDone, "", "implement.1:done review.1:pass fixes.1:skipped")
}

func TestGapsFixAndReviewAgain(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, small(1))
	g.done(t, r.ID, "implement", VerdictDone, "")
	r = g.done(t, r.ID, "review", VerdictGaps, "No test.")
	expect(t, r, RunRunning, "fixes", "implement.1:done review.1:gaps fixes.1:working")
	r = g.done(t, r.ID, "fixes", VerdictDone, "")
	expect(t, r, RunRunning, "review", "implement.1:done review.1:gaps fixes.1:done review.2:working")
	r = g.done(t, r.ID, "review", VerdictPass, "")
	expect(t, r, RunDone, "", "implement.1:done review.1:gaps fixes.1:done review.2:pass")
}

func TestGapsOverTheLimitPause(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, small(1))
	g.done(t, r.ID, "implement", VerdictDone, "")
	g.done(t, r.ID, "review", VerdictGaps, "")
	g.done(t, r.ID, "fixes", VerdictDone, "")
	r = g.done(t, r.ID, "review", VerdictGaps, "Still no test.")
	expect(t, r, RunPaused, "review", "implement.1:done review.1:gaps fixes.1:done review.2:gaps")
	if r.Reason != "Review still finds gaps after 1 round." {
		t.Fatal(r.Reason)
	}
	// Resume gives one more round.
	if _, err := g.e.Resume(context.Background(), r.ID); err != nil {
		t.Fatal(err)
	}
	r = g.run(t, r.ID)
	expect(t, r, RunRunning, "fixes", "implement.1:done review.1:gaps fixes.1:done review.2:gaps fixes.2:working")

	g = newRig(t, "")
	r = g.start(t, small(0))
	g.done(t, r.ID, "implement", VerdictDone, "")
	r = g.done(t, r.ID, "review", VerdictGaps, "")
	if r.State != RunPaused || r.Reason != "Review finds gaps, and the runbook gives it no fix round." {
		t.Fatalf("rounds 0: %s %q", r.State, r.Reason)
	}
}

func TestGateAndApprove(t *testing.T) {
	g := newRig(t, "")
	b := linear()
	b.Steps[1].PauseBefore = true
	r := g.start(t, b)
	r = g.done(t, r.ID, "plan", VerdictDone, "")
	expect(t, r, RunGate, "build", "plan.1:done build.1:waits")
	if g.l.Count() != 1 {
		t.Fatal("the gate launched")
	}
	if _, err := g.e.Done(context.Background(), r.ID, "build", StepDone{Verdict: VerdictDone}); kind(err) != app.Conflict {
		t.Fatalf("done at the gate: %v", err)
	}
	for _, f := range []func(context.Context, string) (RunbookRun, error){g.e.Pause, g.e.Resume} {
		if _, err := f(context.Background(), r.ID); kind(err) != app.Conflict {
			t.Fatalf("pause or resume at the gate: %v", err)
		}
	}
	if _, err := g.e.Approve(context.Background(), r.ID); err != nil {
		t.Fatal(err)
	}
	r = g.run(t, r.ID)
	expect(t, r, RunRunning, "build", "plan.1:done build.1:working")
	if _, err := g.e.Approve(context.Background(), r.ID); kind(err) != app.Conflict {
		t.Fatalf("approve of a running run: %v", err)
	}
}

func TestBlockedPausesAndResumeRunsANewRound(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, linear())
	r = g.done(t, r.ID, "plan", VerdictBlocked, "The item has no scope.")
	expect(t, r, RunPaused, "plan", "plan.1:blocked")
	if r.Reason != "The item has no scope." {
		t.Fatal(r.Reason)
	}
	if _, err := g.e.Resume(context.Background(), r.ID); err != nil {
		t.Fatal(err)
	}
	r = g.run(t, r.ID)
	expect(t, r, RunRunning, "plan", "plan.1:blocked plan.2:working")
	if g.l.Last().Title != "OVERSIRE-341 · 1 Plan · r2" {
		t.Fatal(g.l.Last().Title)
	}
}

func TestSessionFollow(t *testing.T) {
	g := newRig(t, "")
	g.l.Turn = false
	r := g.start(t, linear())
	expect(t, r, RunRunning, "plan", "plan.1:starting")
	cases := []struct {
		s    session.DaemonSession
		want StepState
	}{
		{session.DaemonSession{State: session.PhaseDone, Reason: session.ReasonTurnEnd}, StepStarting}, // the start of Claude, before the prompt
		{session.DaemonSession{State: session.PhaseWorking}, StepWorking},
		{session.DaemonSession{State: session.PhaseWaiting, Reason: session.ReasonQuestion}, StepAsks},
		{session.DaemonSession{State: session.PhaseWaiting, Reason: session.ReasonPermission}, StepAsks},
		{session.DaemonSession{State: session.PhaseWaiting, Reason: session.ReasonTurnEnd}, StepWorking},
		{session.DaemonSession{State: session.PhaseDone, Reason: session.ReasonQuestion, Prompt: "x"}, StepAsks},
		{session.DaemonSession{State: session.PhaseDone, Reason: session.ReasonTurnEnd, Prompt: "x"}, StepEnded},
	}
	for _, c := range cases {
		c.s.ID, c.s.Runtime = "pane-1", "orca"
		g.b.Set(c.s)
		g.e.check(context.Background())
		r = g.run(t, r.ID)
		if r.Steps[0].State != c.want {
			t.Fatalf("%s %s: %s, want %s", c.s.State, c.s.Reason, r.Steps[0].State, c.want)
		}
	}
	if r.State != RunPaused || r.Reason != reasonEnded {
		t.Fatalf("run %s %q", r.State, r.Reason)
	}
	// A late verdict of the session that ended goes on.
	r = g.done(t, r.ID, "plan", VerdictDone, "")
	expect(t, r, RunRunning, "build", "plan.1:done build.1:starting")
}

func TestLimitedStepKeepsWorking(t *testing.T) {
	g := newRig(t, "")
	g.l.Turn = false
	r := g.start(t, linear())
	expect(t, r, RunRunning, "plan", "plan.1:starting")
	g.b.Set(session.DaemonSession{ID: "pane-1", Runtime: "orca", State: session.PhaseLimited,
		Limit: &session.SessionLimit{Resume: session.LimitPlanned, ResumeAt: &t0, InRow: 0, Cap: 3}})
	g.e.check(context.Background())
	r = g.run(t, r.ID)
	if r.Steps[0].State != StepWorking || r.State != RunRunning {
		t.Fatalf("run %s, step %s", r.State, r.Steps[0].State)
	}
}

func TestLimitedWithoutPlanPausesTheRun(t *testing.T) {
	for _, limit := range []*session.SessionLimit{nil, {Resume: session.LimitUnknownReset}, {Resume: session.LimitOff}, {Resume: session.LimitStopped}, {Resume: session.LimitFailed}} {
		g := newRig(t, "")
		g.l.Turn = false
		r := g.start(t, linear())
		g.b.Set(session.DaemonSession{ID: "pane-1", Runtime: "orca", State: session.PhaseLimited, Limit: limit})
		g.e.check(context.Background())
		r = g.run(t, r.ID)
		expect(t, r, RunPaused, "plan", "plan.1:ended")
		if r.Reason != reasonEnded {
			t.Fatalf("reason %q", r.Reason)
		}
	}
}

// The Stop hook says done while a background sub-agent works. Orca then says working.
func TestShortDoneKeepsTheStep(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, linear())
	set := func(p session.SessionPhase) {
		g.b.Set(session.DaemonSession{ID: "pane-1", Runtime: "orca", State: p, Reason: session.ReasonTurnEnd, Prompt: "x", StateSince: g.c.Now()})
		g.e.check(context.Background())
	}
	set(session.PhaseWorking)
	set(session.PhaseDone)
	g.c.Add(session.EndWait - time.Second)
	g.e.check(context.Background())
	r = g.run(t, r.ID)
	expect(t, r, RunRunning, "plan", "plan.1:working")
	set(session.PhaseWorking)
	g.c.Add(time.Minute)
	g.e.check(context.Background())
	expect(t, g.run(t, r.ID), RunRunning, "plan", "plan.1:working")

	set(session.PhaseDone)
	g.c.Add(session.EndWait)
	g.e.check(context.Background())
	r = g.run(t, r.ID)
	if r.State != RunPaused || r.Reason != reasonEnded || r.Steps[0].State != StepEnded {
		t.Fatalf("run %s %q, step %s", r.State, r.Reason, r.Steps[0].State)
	}
}

func TestSessionGoneOrFailed(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, linear())
	g.b.Set(session.DaemonSession{ID: "pane-1", Runtime: "orca", State: session.PhaseWorking})
	g.b.Drop("pane-1")
	g.e.check(context.Background())
	if r = g.run(t, r.ID); r.Steps[0].State != StepWorking {
		t.Fatal("a gone session in the sync time ended the step")
	}
	g.c.Add(SyncWait)
	g.e.check(context.Background())
	r = g.run(t, r.ID)
	expect(t, r, RunPaused, "plan", "plan.1:ended")

	g = newRig(t, "")
	r = g.start(t, linear())
	g.b.Set(session.DaemonSession{ID: "pane-1", Runtime: "oversire", State: session.PhaseFailed, Reason: session.ReasonError})
	g.e.check(context.Background())
	r = g.run(t, r.ID)
	expect(t, r, RunPaused, "plan", "plan.1:ended")
}

func TestLaunchFails(t *testing.T) {
	g := newRig(t, "")
	g.l.Fail["build"] = errors.New("Orca has no workspace at /r/app")
	r := g.start(t, linear())
	r = g.done(t, r.ID, "plan", VerdictDone, "")
	expect(t, r, RunPaused, "build", "plan.1:done build.1:failed")
	if r.Reason != "The step did not start: Orca has no workspace at /r/app" {
		t.Fatal(r.Reason)
	}
	delete(g.l.Fail, "build")
	act(t, g.e.Resume, r.ID)
	r = g.run(t, r.ID)
	expect(t, r, RunRunning, "build", "plan.1:done build.1:failed build.2:working")
}

func TestStop(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, linear())
	r, err := g.e.Stop(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, r, RunStopped, "plan", "plan.1:ended")
	if len(g.l.Stops) != 1 || g.l.Stops[0].ID != "term-1" {
		t.Fatalf("stops %+v", g.l.Stops)
	}
	if _, err := g.e.Stop(context.Background(), r.ID); kind(err) != app.Conflict {
		t.Fatalf("stop again: %v", err)
	}
	if _, err := g.e.Stop(context.Background(), "rb_00000000"); kind(err) != app.NotFound {
		t.Fatalf("stop of no run: %v", err)
	}
}

func TestRetryAddsARound(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, linear())
	if _, err := g.e.Retry(context.Background(), r.ID, "plan"); kind(err) != app.Conflict {
		t.Fatalf("retry of a live step: %v", err)
	}
	g.done(t, r.ID, "plan", VerdictDone, "")
	r = g.done(t, r.ID, "build", VerdictBlocked, "No access.")
	if _, err := g.e.Retry(context.Background(), r.ID, "plan"); err != nil {
		t.Fatal(err)
	}
	r = g.run(t, r.ID)
	expect(t, r, RunRunning, "plan", "plan.1:done build.1:blocked plan.2:working")
	r = g.done(t, r.ID, "plan", VerdictDone, "")
	expect(t, r, RunRunning, "build", "plan.1:done build.1:blocked plan.2:done build.2:working")
	if _, err := g.e.Retry(context.Background(), r.ID, "nope"); kind(err) != app.NotFound {
		t.Fatalf("retry of no step: %v", err)
	}
}

// A retry of a review or of its fix step never gives a start key two times, and the round limit counts only reviews.
func TestRetryInAReviewLoop(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, small(2))
	retry := func(step string) {
		t.Helper()
		if _, err := g.e.Retry(context.Background(), r.ID, step); err != nil {
			t.Fatal(err)
		}
		g.run(t, r.ID)
	}
	g.done(t, r.ID, "implement", VerdictDone, "")
	g.done(t, r.ID, "review", VerdictGaps, "No test.")
	g.done(t, r.ID, "fixes", VerdictBlocked, "No access.")
	retry("fixes")
	r = g.done(t, r.ID, "fixes", VerdictDone, "")
	expect(t, r, RunRunning, "review", "implement.1:done review.1:gaps fixes.1:blocked fixes.2:done review.2:working")
	r = g.done(t, r.ID, "review", VerdictGaps, "Still no test.")
	expect(t, r, RunRunning, "fixes", "implement.1:done review.1:gaps fixes.1:blocked fixes.2:done review.2:gaps fixes.3:working")
	g.done(t, r.ID, "fixes", VerdictBlocked, "No access.")
	retry("review")
	g.done(t, r.ID, "review", VerdictBlocked, "No access.")
	retry("review")
	g.done(t, r.ID, "review", VerdictBlocked, "No access.")
	retry("fixes")
	g.done(t, r.ID, "fixes", VerdictDone, "")
	keys := map[string]bool{}
	for _, q := range g.l.Requests {
		if keys[q.Key] {
			t.Fatalf("%s started two times", q.Key)
		}
		keys[q.Key] = true
	}
}

func TestSkip(t *testing.T) {
	g := newRig(t, "")
	b := linear()
	b.Steps = append(b.Steps, settings.RunbookStep{ID: "ship", Name: "Ship", Agent: "claude", Prompt: prompt("Ship.")})
	r := g.start(t, b)
	if _, err := g.e.Skip(context.Background(), r.ID, "build"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.e.Skip(context.Background(), r.ID, "plan"); err != nil {
		t.Fatal(err)
	}
	r = g.run(t, r.ID)
	expect(t, r, RunRunning, "ship", "plan.1:skipped build.1:skipped ship.1:working")
	if len(g.l.Stops) != 1 || g.l.Stops[0].ID != "term-1" {
		t.Fatalf("the skip did not stop the session: %+v", g.l.Stops)
	}
	if _, err := g.e.Skip(context.Background(), r.ID, "plan"); kind(err) != app.Conflict {
		t.Fatalf("skip of a past step: %v", err)
	}
	r = g.done(t, r.ID, "ship", VerdictDone, "")
	expect(t, r, RunDone, "", "plan.1:skipped build.1:skipped ship.1:done")
}

func TestPatch(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, linear())
	if _, err := g.e.Patch(context.Background(), r.ID, "plan", StepPatch{Prompt: prompt("Other.")}); kind(err) != app.Conflict {
		t.Fatalf("patch after the start: %v", err)
	}
	if _, err := g.e.Patch(context.Background(), r.ID, "build", StepPatch{Agent: "codex"}); kind(err) != app.Invalid {
		t.Fatalf("patch with an unknown agent: %v", err)
	}
	_, err := g.e.Patch(context.Background(), r.ID, "build", StepPatch{Prompt: "No done {nope}."})
	var e *Error
	if !errors.As(err, &e) || e.Kind != app.Invalid || len(e.Problems) != 2 || e.Problems[0].Step != "build" {
		t.Fatalf("patch with a bad prompt: %v", err)
	}
	if _, err := g.e.Patch(context.Background(), r.ID, "build", StepPatch{}); kind(err) != app.Invalid {
		t.Fatalf("empty patch: %v", err)
	}
	if _, err := g.e.Patch(context.Background(), r.ID, "nope", StepPatch{Agent: "claude"}); kind(err) != app.NotFound {
		t.Fatalf("patch of no step: %v", err)
	}
	r, err = g.e.Patch(context.Background(), r.ID, "build", StepPatch{Agent: "codex", Launch: &session.AgentLaunch{CLI: "codex", Profile: "codex"}, Prompt: prompt("Build only the store of {key}.")})
	if err != nil {
		t.Fatal(err)
	}
	if r.Runbook.Steps[1].Agent != "codex" || r.Agents["codex"].CLI != "codex" {
		t.Fatalf("patched run %+v", r.Runbook.Steps[1])
	}
	g.done(t, r.ID, "plan", VerdictDone, "")
	if req := g.l.Last(); req.Agent != "codex" || req.Profile != "codex" || !strings.HasPrefix(req.Prompt, "Build only the store of OVERSIRE-341.") {
		t.Fatalf("request after the patch %+v", req)
	}
}

func TestStartRefusals(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, linear())
	_, err := g.e.Start(context.Background(), RunbookStart{Item: item, Repo: "/r/app", Runbook: linear(), Agents: agents})
	if kind(err) != app.Conflict || !strings.Contains(err.Error(), r.ID) {
		t.Fatalf("second open run: %v", err)
	}
	bad := linear()
	bad.Steps[1].Agent = "nobody"
	_, err = g.e.Start(context.Background(), RunbookStart{Item: item, Repo: "/r/app", Runbook: bad, Agents: agents})
	var e *Error
	if !errors.As(err, &e) || e.Kind != app.Invalid || len(e.Problems) != 1 || e.Problems[0].Step != "build" {
		t.Fatalf("bad agent: %v %+v", err, e)
	}
	other := item
	other.Key = "OVERSIRE-9"
	if _, err := g.e.Start(context.Background(), RunbookStart{Item: other, Repo: "/r/app", Runtime: "conductor", Runbook: linear(), Agents: agents}); kind(err) != app.Invalid {
		t.Fatalf("unknown runtime: %v", err)
	}
	act(t, g.e.Stop, r.ID)
	g.c.Add(time.Minute)
	if _, err := g.e.Start(context.Background(), RunbookStart{Item: item, Repo: "/r/app", Runtime: "oversire", Runbook: linear(), Agents: agents}); err != nil {
		t.Fatalf("a run after a stopped run: %v", err)
	}
	g.e.wg.Wait()
	if g.l.Runtimes[len(g.l.Runtimes)-1] != "oversire" {
		t.Fatal(g.l.Runtimes)
	}
	if list := g.e.List("OVERSIRE-341"); len(list) != 2 || list[0].Runtime != "oversire" {
		t.Fatalf("list %+v", list)
	}
}

func TestStartAt(t *testing.T) {
	g := newRig(t, "")
	r, err := g.e.Start(context.Background(), RunbookStart{Item: item, Repo: "/r/app", Runbook: small(1), Agents: agents, StartAt: "review", Notes: "Implement: done by hand."})
	if err != nil {
		t.Fatal(err)
	}
	r = g.run(t, r.ID)
	expect(t, r, RunRunning, "review", "implement.1:skipped review.1:working")
	if p := g.l.Last().Prompt; !strings.Contains(p, "Notes: Implement: done by hand..") {
		t.Fatal(p)
	}
	if _, err := g.e.Start(context.Background(), RunbookStart{Item: session.ItemRef{Key: "X-1"}, Repo: "/r", Runbook: small(1), Agents: agents, StartAt: "nope"}); kind(err) != app.Invalid {
		t.Fatalf("start at no step: %v", err)
	}
}

func TestWrongVerdicts(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, small(1))
	for _, c := range []struct {
		step string
		v    Verdict
		want app.Kind
	}{
		{"implement", VerdictPass, app.Invalid},
		{"implement", "maybe", app.Invalid},
		{"review", VerdictPass, app.Conflict},
		{"nope", VerdictDone, app.NotFound},
	} {
		if _, err := g.e.Done(context.Background(), r.ID, c.step, StepDone{Verdict: c.v}); kind(err) != c.want {
			t.Errorf("%s %s: %v", c.step, c.v, err)
		}
	}
	_, err := g.e.Done(context.Background(), r.ID, "review", StepDone{Verdict: VerdictPass})
	if err == nil || err.Error() != "The step review is not the current step. The current step is implement (Implement)." {
		t.Fatal(err)
	}
	g.done(t, r.ID, "implement", VerdictDone, "")
	if _, err := g.e.Done(context.Background(), r.ID, "review", StepDone{Verdict: VerdictDone}); kind(err) != app.Invalid {
		t.Fatalf("done on a review: %v", err)
	}
	r = g.done(t, r.ID, "review", VerdictGaps, strings.Repeat("é", 400))
	if n := len([]rune(r.Steps[1].Note)); n != MaxNote {
		t.Fatalf("note of %d characters", n)
	}
}

func TestPauseAfterTheCurrentStep(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, linear())
	r, err := g.e.Pause(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, r, RunPaused, "plan", "plan.1:working")
	if _, err := g.e.Pause(context.Background(), r.ID); kind(err) != app.Conflict {
		t.Fatalf("pause again: %v", err)
	}
	r = g.done(t, r.ID, "plan", VerdictDone, "")
	expect(t, r, RunPaused, "plan", "plan.1:done")
	if g.l.Count() != 1 || r.Reason != reasonPaused {
		t.Fatalf("%d launches, reason %q", g.l.Count(), r.Reason)
	}
	act(t, g.e.Resume, r.ID)
	r = g.run(t, r.ID)
	expect(t, r, RunRunning, "build", "plan.1:done build.1:working")

	// Resume before the step ends: the step goes on.
	act(t, g.e.Pause, r.ID)
	act(t, g.e.Resume, r.ID)
	r = g.run(t, r.ID)
	expect(t, r, RunRunning, "build", "plan.1:done build.1:working")
}

func TestOversireSessionStopsAfterTheVerdict(t *testing.T) {
	g := newRig(t, "")
	r, _ := g.e.Start(context.Background(), RunbookStart{Item: item, Repo: "/r/app", Runtime: "oversire", Runbook: linear(), Agents: agents})
	g.done(t, r.ID, "plan", VerdictDone, "")
	if len(g.l.Stops) != 1 || g.l.Stops[0].ID != "term-1" {
		t.Fatalf("stops %+v", g.l.Stops)
	}
	g = newRig(t, "")
	r = g.start(t, linear())
	g.done(t, r.ID, "plan", VerdictDone, "")
	if len(g.l.Stops) != 0 {
		t.Fatal("an Orca terminal closed after the verdict")
	}
}

func TestRestart(t *testing.T) {
	t.Run("starting with no session", func(t *testing.T) {
		g := newRig(t, "")
		g.l.Fail["plan"] = errors.New("crash")
		r := g.start(t, linear())
		// The daemon stopped during the launch: the file says starting, with no session.
		raw, _ := g.e.Get(r.ID)
		raw.State, raw.Reason, raw.Steps[0].State, raw.Steps[0].Ended = RunRunning, "", StepStarting, nil
		g.save(t, raw)
		e := g.reopen()
		e.check(context.Background())
		if r = g.run(t, r.ID); r.Steps[0].State != StepStarting {
			t.Fatal("paused before the wait")
		}
		g.b.Set(session.DaemonSession{ID: "p9", Runtime: "orca", Key: stepKey(r.ID, "plan", 1), State: session.PhaseWorking})
		e.check(context.Background())
		if r = g.run(t, r.ID); r.Steps[0].DaemonSession != "p9" || r.Steps[0].State != StepWorking {
			t.Fatalf("the key did not find the session: %+v", r.Steps[0])
		}

		g.b.Drop("p9")
		raw.Steps[0].State = StepStarting
		g.save(t, raw)
		e = g.reopen()
		g.c.Add(StartWait)
		e.check(context.Background())
		r = g.run(t, r.ID)
		expect(t, r, RunPaused, "plan", "plan.1:failed")
		if r.Reason != reasonNoStart {
			t.Fatal(r.Reason)
		}
	})
	t.Run("working", func(t *testing.T) {
		g := newRig(t, "")
		r := g.start(t, linear())
		e := g.reopen()
		e.check(context.Background())
		if r = g.run(t, r.ID); r.Steps[0].State != StepWorking {
			t.Fatal("ended in the sync time")
		}
		g.b.Set(session.DaemonSession{ID: "pane-1", Runtime: "orca", State: session.PhaseWaiting, Reason: session.ReasonQuestion})
		g.c.Add(SyncWait)
		e.check(context.Background())
		if r = g.run(t, r.ID); r.Steps[0].State != StepAsks {
			t.Fatal(trail(r))
		}
		r = g.done(t, r.ID, "plan", VerdictDone, "")
		expect(t, r, RunRunning, "build", "plan.1:done build.1:working")

		e = g.reopen()
		g.c.Add(SyncWait)
		e.check(context.Background())
		r = g.run(t, r.ID)
		expect(t, r, RunPaused, "build", "plan.1:done build.1:ended")
	})
	t.Run("gate, paused, done and stopped", func(t *testing.T) {
		g := newRig(t, "")
		b := linear()
		b.Steps[1].PauseBefore = true
		gate := g.start(t, b)
		g.done(t, gate.ID, "plan", VerdictDone, "")
		raw := g.startFor(t, linear(), "OVERSIRE-2")
		e := g.reopen()
		if _, err := e.Pause(context.Background(), raw.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Done(context.Background(), raw.ID, "plan", StepDone{Verdict: VerdictDone}); err != nil {
			t.Fatal(err)
		}
		e.wg.Wait()

		e = g.reopen()
		g.c.Add(time.Hour)
		e.check(context.Background())
		r := g.run(t, gate.ID)
		expect(t, r, RunGate, "build", "plan.1:done build.1:waits")
		r = g.run(t, raw.ID)
		expect(t, r, RunPaused, "plan", "plan.1:done")
		act(t, e.Approve, gate.ID)
		r = g.run(t, gate.ID)
		expect(t, r, RunRunning, "build", "plan.1:done build.1:working")
		act(t, e.Resume, raw.ID)
		r = g.done(t, raw.ID, "build", VerdictDone, "")
		expect(t, r, RunDone, "", "plan.1:done build.1:done")
		act(t, e.Stop, gate.ID)

		e = g.reopen()
		e.check(context.Background())
		if r = g.run(t, raw.ID); r.State != RunDone {
			t.Fatal(r.State)
		}
		if r = g.run(t, gate.ID); r.State != RunStopped {
			t.Fatal(r.State)
		}
		if n := g.l.Count(); n != 4 {
			t.Fatalf("%d launches", n)
		}
	})
}

func TestRunWakesOnTheBook(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, linear())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = g.e.Run(ctx) }() // it ends with the context of the test
	g.b.Set(session.DaemonSession{ID: "pane-1", Runtime: "orca", State: session.PhaseWaiting, Reason: session.ReasonPermission})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if r, _ = g.e.Get(r.ID); r.Steps[0].State == StepAsks {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(trail(r))
}

func TestStoreKeepsEachRun(t *testing.T) {
	g := newRig(t, "")
	r := g.start(t, linear())
	runs, err := NewStore(g.dir).Load()
	if err != nil || len(runs) != 1 || runs[0].ID != r.ID || runs[0].Updated.IsZero() {
		t.Fatalf("%+v %v", runs, err)
	}
	if runs, err := NewStore(t.TempDir() + "/none").Load(); err != nil || len(runs) != 0 {
		t.Fatalf("no folder: %v %v", runs, err)
	}
}

func TestPatchKeepsTheStartCopy(t *testing.T) {
	g := newRig(t, "")
	b := linear()
	r := g.start(t, b)
	if _, err := g.e.Patch(context.Background(), r.ID, "build", StepPatch{Agent: "x", Launch: &session.AgentLaunch{CLI: "codex"}, Prompt: prompt("Other.")}); err != nil {
		t.Fatal(err)
	}
	if _, ok := agents["x"]; ok || b.Steps[1].Prompt != prompt("Build {key}.") {
		t.Fatal("the patch changed the start")
	}
}

// TestOversireStepsDoNotWait: the oversire runtime reports its sessions before the engine starts,
// so a step with no session ends at once.
func TestOversireStepsDoNotWait(t *testing.T) {
	g := newRig(t, "")
	r, err := g.e.Start(context.Background(), RunbookStart{Item: item, Repo: "/r/app", Runtime: "oversire", Runbook: linear(), Agents: agents})
	if err != nil {
		t.Fatal(err)
	}
	r = g.run(t, r.ID)
	expect(t, r, RunRunning, "plan", "plan.1:working")
	// The daemon restarts, and the runtime does not know the session.
	g.b.Drop(r.Steps[0].DaemonSession)
	e := g.reopen()
	e.check(context.Background())
	r = g.run(t, r.ID)
	expect(t, r, RunPaused, "plan", "plan.1:ended")

	g = newRig(t, "")
	g.l.Fail["plan"] = errors.New("crash")
	r, _ = g.e.Start(context.Background(), RunbookStart{Item: item, Repo: "/r/app", Runtime: "oversire", Runbook: linear(), Agents: agents})
	r = g.run(t, r.ID)
	raw, _ := g.e.Get(r.ID)
	raw.State, raw.Reason, raw.Steps[0].State, raw.Steps[0].Ended = RunRunning, "", StepStarting, nil
	g.save(t, raw)
	e = g.reopen()
	e.check(context.Background())
	r = g.run(t, r.ID)
	expect(t, r, RunPaused, "plan", "plan.1:failed")
	if r.Reason != reasonNoStart {
		t.Fatal(r.Reason)
	}
}

func TestStepCarriesTheAgentEnv(t *testing.T) {
	g := newRig(t, "")
	withEnv := map[string]session.AgentLaunch{"claude": {CLI: "claude", Profile: "claude", Env: map[string]string{"PLANE_ITEM": "OVERSIRE-341"},
		EnvSecrets: map[string]agent.AgentSecretRef{"PLANE_API_TOKEN": {Agent: "claude", Scope: agent.AgentSecretShared}}}}
	b := settings.Runbook{ID: "one", Name: "One", Steps: []settings.RunbookStep{{ID: "implement", Name: "Implement", Agent: "claude", Prompt: prompt("Do {key}.")}}}
	if _, err := g.e.Start(context.Background(), RunbookStart{Item: item, Repo: "/r/app", Runbook: b, Agents: withEnv}); err != nil {
		t.Fatal(err)
	}
	g.e.wg.Wait()
	req := g.l.Last()
	if req.Env["PLANE_ITEM"] != "OVERSIRE-341" || req.EnvSecrets["PLANE_API_TOKEN"] != (agent.AgentSecretRef{Agent: "claude", Scope: "shared"}) {
		t.Fatalf("env %+v %+v", req.Env, req.EnvSecrets)
	}
	bad := map[string]session.AgentLaunch{"claude": {CLI: "claude", Profile: "claude", Env: map[string]string{"OVERSIRE_SESSION": "x"}}}
	other := item
	other.Key = "OVERSIRE-9"
	var e *Error
	if _, err := g.e.Start(context.Background(), RunbookStart{Item: other, Repo: "/r/app", Runbook: b, Agents: bad}); !errors.As(err, &e) || e.Kind != app.Invalid {
		t.Fatalf("a reserved key: %v", err)
	}
}

func TestStepLaunchCarriesAccount(t *testing.T) {
	g := newRig(t, "")
	agents := map[string]session.AgentLaunch{"claude": {CLI: "claude", Profile: "glm", DefinedAccount: "claude:zai", Mode: "plan", Model: "glm-5.3"}}
	b := settings.Runbook{ID: "one", Name: "One", Steps: []settings.RunbookStep{{ID: "implement", Name: "Implement", Agent: "claude", Prompt: prompt("Do {key}.")}}}
	if _, err := g.e.Start(context.Background(), RunbookStart{Item: item, Repo: "/r/app", Runbook: b, Agents: agents}); err != nil {
		t.Fatal(err)
	}
	g.e.wg.Wait()
	req := g.l.Last()
	if req.DefinedAccount != "claude:zai" || req.Mode != "plan" || req.Model != "glm-5.3" || req.Profile != "glm" || !strings.HasPrefix(req.Key, "runbook:") {
		t.Fatalf("request %+v", req)
	}
	bad := map[string]session.AgentLaunch{"claude": {CLI: "claude", Profile: "claude", DefinedAccount: "zai"}}
	other := item
	other.Key = "OVERSIRE-9"
	var e *Error
	if _, err := g.e.Start(context.Background(), RunbookStart{Item: other, Repo: "/r/app", Runbook: b, Agents: bad}); !errors.As(err, &e) || e.Kind != app.Invalid {
		t.Fatalf("a bad account id: %v", err)
	}
}

// OVERSIRE-1147: the run keeps the origin of the start, also after a restart of the daemon. A start by hand has none.
func TestStartKeepsOrigin(t *testing.T) {
	g := newRig(t, "")
	r, err := g.e.Start(context.Background(), RunbookStart{Item: item, Repo: "/r/app", Runbook: small(0), Agents: agents, Origin: RunOriginAutopilot})
	if err != nil {
		t.Fatal(err)
	}
	if r = g.run(t, r.ID); r.Origin != RunOriginAutopilot {
		t.Fatalf("origin %q", r.Origin)
	}
	if got, ok := g.reopen().Get(r.ID); !ok || got.Origin != RunOriginAutopilot {
		t.Fatalf("after the restart %+v %v", got, ok)
	}
	if r = g.startFor(t, small(0), "OVERSIRE-9"); r.Origin != "" {
		t.Fatalf("a start by hand has the origin %q", r.Origin)
	}
}

// TestAutopilotStepPromptHasThePaceRule: the daemon paces the steps of a run that the autopilot started, so the
// prompt of each step ends with the rule that makes its agent ask the pace. A run that you started keeps its prompts.
func TestAutopilotStepPromptHasThePaceRule(t *testing.T) {
	g := newRig(t, "")
	r, err := g.e.Start(context.Background(), RunbookStart{Item: item, Repo: "/r/app", Runbook: small(0), Agents: agents, Origin: RunOriginAutopilot})
	if err != nil {
		t.Fatal(err)
	}
	r = g.run(t, r.ID)
	req := g.l.Last()
	if !strings.HasPrefix(req.Prompt, "Implement OVERSIRE-341. Then run "+DoneCommand(r.ID, "implement")+" --verdict done.") || !strings.HasSuffix(req.Prompt, "\n\n"+pace.PaceRule) {
		t.Fatalf("prompt %q", req.Prompt)
	}
	g.done(t, r.ID, "implement", VerdictDone, "Stored.")
	if req = g.l.Last(); !strings.HasSuffix(req.Prompt, "\n\n"+pace.PaceRule) {
		t.Fatalf("the second step %q", req.Prompt)
	}
	g.startFor(t, small(0), "OVERSIRE-9")
	if req = g.l.Last(); strings.Contains(req.Prompt, "pace gate") || !strings.HasSuffix(req.Prompt, "--verdict done.") {
		t.Fatalf("a run with no origin %q", req.Prompt)
	}
}

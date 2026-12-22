package conduct

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

var (
	t0  = time.Date(2026, 12, 21, 20, 10, 0, 0, time.UTC)
	t1  = t0.Add(10 * time.Minute)
	t2  = t0.Add(20 * time.Minute)
	you = server.Who{Type: wire.ActorHuman, Via: "cli"}
	bot = server.Who{Type: wire.ActorAgent, Name: "claude/s1", Via: "cli"}
)

// epicScope is the scope of the epic 4a44bd, as the CLI reads it from the tracker.
var epicScope = wire.ConductScope{Kind: wire.ConductEpic, Project: "OVERSIRE", Epic: "4a44bd3c-1e9f-4c2a-9a7e-0b5c1d2e3f40", ShortID: "4a44bd",
	Item: "EPIC-7C21B1F0C2D4", Title: "Critical path"}

// run makes a running run of the epic 4a44bd with one worker.
func run(id string, state wire.ConductState, started time.Time) wire.ConductRun {
	return wire.ConductRun{ID: id, Scope: epicScope,
		Machine: "mbp", Root: "/Users/fritz/Projects/oversire-workspace", Repos: []string{"oversire", "cli"}, Branch: "epic-4a44bd", Worktree: "/Users/fritz/Projects/oversire-workspace/.wt/epic-4a44bd",
		Base: map[string]string{"oversire": "1600f40"}, Files: "/data/conduct-files/" + id, Slots: 4, Workers: wire.ConductSubagent,
		Gates:     wire.ConductGates{Merge: wire.MergeGateTouched, Finish: wire.FinishMerge, Extra: []string{}},
		Conductor: wire.ConductConductor{Session: "ses_1", Harness: "opencode"}, State: state, Started: started, Updated: started,
		Tickets: []wire.ConductWorker{{Key: "OVERSIRE-1068", Title: "Map canvas", Blockers: []string{}, External: []string{}, Repos: []string{"oversire"}, Kind: wire.ConductSubagent, State: wire.WorkerWorking, Started: &started}},
		Log:     []wire.ConductLogLine{{At: started, Text: "Run started.", ActorType: wire.ActorHuman}}}
}

func kinds(r wire.ConductRun) string {
	var out []string
	for _, l := range r.Log {
		out = append(out, l.Kind)
	}
	return strings.Join(out, ",")
}

func ids(runs []wire.ConductRun) string {
	var out []string
	for _, r := range runs {
		out = append(out, r.ID)
	}
	return strings.Join(out, " ")
}

// rig is an engine on a temporary folder with a clock that the test moves, and the frames that it told.
type rig struct {
	e      *Engine
	dir    string
	now    time.Time
	frames []wire.ConductRun
	pace   *fakePacer // nil: the engine has no pacer
}

func newRig(t *testing.T, runs ...wire.ConductRun) *rig {
	t.Helper()
	g := &rig{dir: filepath.Join(t.TempDir(), "conduct"), now: t0}
	s := NewStore(g.dir)
	for _, r := range runs {
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	g.open()
	return g
}

// open makes a new engine on the same folder, as a daemon restart does.
func (g *rig) open() *Engine {
	var pacer Pacer
	if g.pace != nil {
		pacer = g.pace
	}
	g.e = NewEngine(NewStore(g.dir), pacer, func(r wire.ConductRun) { g.frames = append(g.frames, r) }, func() time.Time { return g.now })
	g.e.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	return g.e
}

// fakePacer is a Pacer that holds the given accounts. asked keeps each question.
type fakePacer struct {
	holds map[string]wire.PaceHold
	asked []string
}

func (p *fakePacer) Hold(account string, work wire.PaceWork) (wire.PaceHold, bool) {
	p.asked = append(p.asked, account+" "+string(work))
	h, ok := p.holds[account]
	return h, ok
}

// openTickets makes n ready tickets of the run, in the order of the plan.
func openTickets(n int) []wire.ConductWorker {
	var out []wire.ConductWorker
	for i := range n {
		out = append(out, wire.ConductWorker{Key: fmt.Sprintf("OVERSIRE-%d", 1070+i), Title: fmt.Sprintf("Ticket %d", i), Blockers: []string{}, External: []string{},
			Repos: []string{"oversire"}, Kind: wire.ConductSubagent, State: wire.WorkerOpen})
	}
	return out
}

// startOf makes the body of a start of the epic 4a44bd with the tickets, as the CLI sends it.
func startOf(tickets ...wire.ConductWorker) wire.ConductStart {
	return wire.ConductStart{Scope: epicScope, Machine: "mbp", Root: "/Users/fritz/Projects/oversire-workspace", Repos: []string{"oversire", "cli"}, Slots: 4,
		Workers: wire.ConductSubagent, Gates: wire.ConductGates{Merge: wire.MergeGateTouched, Finish: wire.FinishMerge},
		Conductor: wire.ConductConductor{Session: "ses_1", Harness: "opencode", Account: "opencode:glm"}, Tickets: tickets}
}

// started makes a running run of the epic 4a44bd with the tickets, as a start stores it.
func started(t *testing.T, g *rig, tickets ...wire.ConductWorker) wire.ConductRun {
	t.Helper()
	r, err := g.e.Start(startOf(tickets...), you)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func keys[T any](list []T, key func(T) string) string {
	var out []string
	for _, x := range list {
		out = append(out, key(x))
	}
	return strings.Join(out, ",")
}

func (g *rig) get(t *testing.T, id string) wire.ConductRun {
	t.Helper()
	r, ok := g.e.Get(id)
	if !ok {
		t.Fatalf("no run %s", id)
	}
	return r
}

func TestPauseHoldsAndResumeGoesOn(t *testing.T) {
	g := newRig(t, run("r-4a44bd", wire.ConductRunning, t0))
	g.now = t1
	r, err := g.e.Pause("r-4a44bd", you)
	if err != nil || r.State != wire.ConductPaused || r.Reason != "Paused by you." || !r.Updated.Equal(t1) || r.Ended != nil {
		t.Fatalf("%+v %v", r, err)
	}
	if l := r.Log[1]; kinds(r) != ",conduct.paused" || l.ActorType != wire.ActorHuman || l.Actor != "" || !l.At.Equal(t1) {
		t.Fatalf("%v %+v", kinds(r), r.Log)
	}
	// The workers go on: their state does not change.
	if r.Tickets[0].State != wire.WorkerWorking {
		t.Fatalf("%+v", r.Tickets[0])
	}
	// The pause is on disk: a restart keeps it. The app got the frame.
	g.open()
	if got := g.get(t, "r-4a44bd"); got.State != wire.ConductPaused || !got.Updated.Equal(t1) || len(g.frames) != 1 {
		t.Fatalf("%+v %d frames", got, len(g.frames))
	}

	// A person resumes. An agent that pauses signs the reason and the line.
	g.now = t2
	if r, err = g.e.Resume("r-4a44bd", you); err != nil || r.State != wire.ConductRunning || r.Reason != "" || !r.Updated.Equal(t2) {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err = g.e.Pause("r-4a44bd", bot); err != nil || r.Reason != "Paused by claude/s1." || r.Log[3].Actor != "claude/s1" || r.Log[3].ActorType != wire.ActorAgent {
		t.Fatalf("%+v %v", r, err)
	}
	if k := kinds(r); k != ",conduct.paused,conduct.resumed,conduct.paused" {
		t.Fatalf("%v", k)
	}
}

func TestStopEndsTheRun(t *testing.T) {
	g := newRig(t, run("r-4a44bd", wire.ConductRunning, t0), run("r-other", wire.ConductRunning, t0))
	g.now = t1
	r, err := g.e.Stop("r-4a44bd", you)
	if err != nil || r.State != wire.ConductStopped || r.Ended == nil || !r.Ended.Equal(t1) || r.State.Open() {
		t.Fatalf("%+v %v", r, err)
	}
	if last := r.Log[len(r.Log)-1]; last.Kind != "conduct.finished" || last.ActorType != wire.ActorHuman {
		t.Fatalf("%+v", last)
	}
	// A stopped run stays in the record, and it is not open.
	if got := g.get(t, "r-4a44bd"); got.State != wire.ConductStopped || ids(g.e.List(true, "")) != "r-other" {
		t.Fatalf("%+v", got)
	}
	if _, err = g.e.Stop("r-4a44bd", you); !server.Conflict.Of(err) || err.Error() != "The run is stopped." {
		t.Fatalf("%v", err)
	}
}

func TestPauseRefusesAClosedRun(t *testing.T) {
	g := newRig(t, run("r-paused", wire.ConductPaused, t0), run("r-done", wire.ConductDone, t0), run("r-running", wire.ConductRunning, t0))
	before := g.e.List(false, "")
	for _, c := range []struct {
		call func(string, server.Who) (wire.ConductRun, error)
		id   string
		kind server.RefusalKind
		text string
	}{
		{g.e.Pause, "r-paused", server.Conflict, "Only a running run can pause. The run is paused."},
		{g.e.Pause, "r-done", server.Conflict, "The run is done."},
		{g.e.Resume, "r-running", server.Conflict, "The run is not paused. It is running."},
		{g.e.Resume, "r-done", server.Conflict, "The run is done."},
		{g.e.Stop, "r-done", server.Conflict, "The run is done."},
		{g.e.Pause, "r-nope", server.NotFound, "There is no run r-nope."},
		{g.e.Resume, "r-nope", server.NotFound, "There is no run r-nope."},
		{g.e.Stop, "r-nope", server.NotFound, "There is no run r-nope."},
	} {
		g.now = t1
		r, err := c.call(c.id, you)
		if r.ID != "" || !c.kind.Of(err) || err.Error() != c.text {
			t.Errorf("%s %s: %+v %v", c.id, c.text, r, err)
		}
	}
	// A refusal changes nothing and tells nothing.
	if after := g.e.List(false, ""); !reflect.DeepEqual(after, before) || len(g.frames) != 0 {
		t.Fatalf("%+v %d frames", after, len(g.frames))
	}
}

func TestListFiltersOpenAndWorker(t *testing.T) {
	a := run("r-a", wire.ConductRunning, t0)
	b := run("r-b", wire.ConductDone, t2)
	b.Tickets[0].State = wire.WorkerMerged
	c := run("r-c", wire.ConductRunning, t1)
	c.Tickets[0].Key = "OVERSIRE-1091"
	g := newRig(t, a, c, b)
	for _, want := range []struct {
		open, worker, ids string
	}{
		{"", "", "r-b r-c r-a"},
		{"1", "", "r-c r-a"},
		{"", "OVERSIRE-1068", "r-b r-a"},
		{"1", "OVERSIRE-1068", "r-a"},
		{"1", "OVERSIRE-1091", "r-c"},
		{"", "OVERSIRE-9", ""},
	} {
		if got := g.e.List(want.open == "1", want.worker); ids(got) != want.ids || got == nil {
			t.Errorf("open %q worker %q: %s", want.open, want.worker, ids(got))
		}
	}
	// A copy: a caller can change it outside the lock.
	runs := g.e.List(false, "")
	runs[0].State = wire.ConductStopped
	if g.get(t, "r-b").State != wire.ConductDone {
		t.Fatal("List gave the run itself")
	}
	if _, ok := g.e.Get("r-nope"); ok {
		t.Fatal("an unknown run")
	}
}

func TestChangeCutsTheLogAndNotifies(t *testing.T) {
	r := run("r-4a44bd", wire.ConductRunning, t0)
	for i := range wire.MaxConductLog + 4 {
		r.Log = append(r.Log, wire.ConductLogLine{At: t0, Text: fmt.Sprintf("line %d", i), ActorType: wire.ActorSystem, Actor: "oversire"})
	}
	g := newRig(t, r)
	g.now = t1
	out, err := g.e.Pause("r-4a44bd", you)
	if err != nil || len(out.Log) != wire.MaxConductLog || out.Log[0].Text != "line 5" || out.Log[len(out.Log)-1].Kind != "conduct.paused" {
		t.Fatalf("%d lines %v", len(out.Log), err)
	}
	// The frame is the run of the answer, and the file has the same log.
	if len(g.frames) != 1 || !reflect.DeepEqual(g.frames[0], out) {
		t.Fatalf("%d frames", len(g.frames))
	}
	g.open()
	if got := g.get(t, "r-4a44bd"); len(got.Log) != wire.MaxConductLog || got.Log[0].Text != "line 5" {
		t.Fatalf("%d lines on disk", len(got.Log))
	}
}

func TestStartMakesTheRun(t *testing.T) {
	g := newRig(t)
	s := startOf(openTickets(2)...)
	s.Tickets[1].Repos = nil
	g.now = t1
	r, err := g.e.Start(s, you)
	if err != nil || r.ID != "r-4a44bd" || r.State != wire.ConductRunning || !r.Started.Equal(t1) || r.Branch != "epic-4a44bd" ||
		r.Worktree != "/Users/fritz/Projects/oversire-workspace/.wt/epic-4a44bd" || r.Files != filepath.Join(filepath.Dir(g.dir), "conduct-files", "r-4a44bd") {
		t.Fatalf("%+v %v", r, err)
	}
	// The log line of the start makes the conduct.started row; the frame went out, and the file is on disk.
	if l := r.Log[0]; kinds(r) != "conduct.started" || l.Text != "Run started: 2 leaf tickets on epic-4a44bd, from main in oversire, cli." || l.ActorType != wire.ActorHuman {
		t.Fatalf("%v %+v", kinds(r), r.Log)
	}
	if len(g.frames) != 1 || !reflect.DeepEqual(g.frames[0], r) || g.get(t, "r-4a44bd").ID != "r-4a44bd" {
		t.Fatalf("%d frames", len(g.frames))
	}
	// A ticket keeps the repos that its spec names (none: all the repos of the run); the JSON of a run has arrays
	// and not null.
	if w := r.Tickets[1]; !reflect.DeepEqual(w.Repos, []string{}) || w.State != wire.WorkerOpen || w.Kind != wire.ConductSubagent || r.Gates.Extra == nil || r.Base == nil {
		t.Fatalf("%+v gates %+v", w, r.Gates)
	}
}

func TestStartRefusesASecondOpenRunOfTheScope(t *testing.T) {
	g := newRig(t)
	started(t, g, openTickets(1)...)
	// The refusal changes nothing: no run, no frame.
	if _, err := g.e.Start(startOf(openTickets(1)...), you); !server.Conflict.Of(err) || err.Error() != "The run r-4a44bd is open for this scope." {
		t.Fatalf("%v", err)
	}
	if got := g.e.List(false, ""); len(got) != 1 || len(g.frames) != 1 {
		t.Fatalf("%d runs, %d frames", len(got), len(g.frames))
	}
	// A closed run of the scope moves the id to -2. The log line names the agent that started it.
	g.now = t2
	if _, err := g.e.Stop("r-4a44bd", you); err != nil {
		t.Fatal(err)
	}
	g.now = t0.Add(time.Hour)
	r, err := g.e.Start(startOf(openTickets(1)...), bot)
	if err != nil || r.ID != "r-4a44bd-2" || r.Log[0].ActorType != wire.ActorAgent || r.Log[0].Actor != "claude/s1" || ids(g.e.List(true, "")) != "r-4a44bd-2" {
		t.Fatalf("%s %v", r.ID, err)
	}
}

func TestStartRefusesAKeyOfAnotherOpenRun(t *testing.T) {
	other := run("r-other", wire.ConductRunning, t0)
	other.Scope = wire.ConductScope{Kind: wire.ConductParent, Project: "OVERSIRE", Key: "OVERSIRE-1097", Item: "OVERSIRE-1097", Title: "Autopilot"}
	other.Tickets[0].Key = "OVERSIRE-1070"
	g := newRig(t, other)
	// The ticket of another open run is a conflict, after the invalid values: the first problem wins.
	s := startOf(openTickets(2)...)
	s.Slots = 9
	if _, err := g.e.Start(s, you); !server.Invalid.Of(err) || err.Error() != "slots must be 1 to 8." {
		t.Fatalf("%v", err)
	}
	s.Slots = 4
	if _, err := g.e.Start(s, you); !server.Conflict.Of(err) || err.Error() != "OVERSIRE-1070 is a ticket of the open run r-other." {
		t.Fatalf("%v", err)
	}
	// The preview says the same. A closed run holds no ticket.
	if p := g.e.Preview(s); len(p.Problems) != 1 || p.Problems[0] != "OVERSIRE-1070 is a ticket of the open run r-other." {
		t.Fatalf("%q", p.Problems)
	}
	g.now = t1
	if _, err := g.e.Stop("r-other", you); err != nil {
		t.Fatal(err)
	}
	if p := g.e.Preview(s); len(p.Problems) != 0 {
		t.Fatalf("%q", p.Problems)
	}
}

func TestStartRefusesBadValues(t *testing.T) {
	g := newRig(t)
	for _, c := range []struct {
		change func(*wire.ConductStart)
		text   string
	}{
		{func(s *wire.ConductStart) { s.Tickets = nil }, "The scope has no leaf ticket."},
		{func(s *wire.ConductStart) { s.Workers = "crowd" }, `The worker kind "crowd" is not subagent or session.`},
		{func(s *wire.ConductStart) { s.Gates.Merge = "all" }, `The merge gate "all" is not touched, each or off.`},
		{func(s *wire.ConductStart) { s.Gates.Finish = "push" }, `The finish mode "push" is not merge or stop.`},
		{func(s *wire.ConductStart) { s.Machine = "" }, "Give the machine, the root and the repos of the run."},
	} {
		s := startOf(openTickets(1)...)
		c.change(&s)
		if r, err := g.e.Start(s, you); r.ID != "" || !server.Invalid.Of(err) || err.Error() != c.text {
			t.Errorf("%s: %+v %v", c.text, r.ID, err)
		}
	}
	if len(g.e.List(false, "")) != 0 || len(g.frames) != 0 {
		t.Fatal("a refused start made a run")
	}
}

func TestStartRefusesDryRunWithLaunch(t *testing.T) {
	g := newRig(t)
	s := startOf(openTickets(1)...)
	s.DryRun, s.Launch = true, true
	if r, err := g.e.Start(s, you); r.ID != "" || !server.Invalid.Of(err) || err.Error() != "A dry run does not launch the conductor." {
		t.Fatalf("%+v %v", r.ID, err)
	}
	if len(g.e.List(false, "")) != 0 {
		t.Fatal("a dry run with a launch made a run")
	}
}

func TestPreviewGivesProblemsNotAnError(t *testing.T) {
	g := newRig(t)
	s := startOf(openTickets(2)...)
	s.Tickets[1].Blockers = []string{"OVERSIRE-9"}
	// Each refusal of the start is a problem of the preview, with the run that the start would make.
	_, err := g.e.Start(s, you)
	p := g.e.Preview(s)
	if !server.Invalid.Of(err) || !reflect.DeepEqual(p.Problems, []string{"OVERSIRE-9 is a blocker of OVERSIRE-1071, but it is not a ticket of the run."}) ||
		err.Error() != p.Problems[0] || p.Run.ID != "r-4a44bd" || p.Run.State != wire.ConductRunning || len(p.Run.Tickets) != 2 || p.Lines[len(p.Lines)-1] != "  problem  "+err.Error() {
		t.Fatalf("%v %+v %q", err, p, p.Lines)
	}
	// A body that the start accepts has no problem.
	if p := g.e.Preview(startOf(openTickets(2)...)); len(p.Problems) != 0 || len(p.Lines) != 7 {
		t.Fatalf("%+v %q", p, p.Lines)
	}
}

func TestStartDryRunSavesNothing(t *testing.T) {
	g := newRig(t)
	g.pace = &fakePacer{holds: map[string]wire.PaceHold{}}
	g.open()
	g.now = t1
	p := g.e.Preview(startOf(openTickets(2)...))
	if p.Run.ID != "r-4a44bd" || p.Allowed != 4 || p.Account != "opencode:glm" || p.Hold != nil || p.Run.Forecast != nil || len(p.Problems) != 0 ||
		!reflect.DeepEqual(p.Agents, []string{}) || !reflect.DeepEqual(p.Problems, []string{}) {
		t.Fatalf("%+v", p)
	}
	if len(p.Lines) != 7 || p.Lines[0] != `Run r-4a44bd · epic 4a44bd "Critical path"` || p.Lines[5] != "  pace     opencode:glm lets the starts now" {
		t.Fatalf("%q", p.Lines)
	}
	// The pace of the account of the next start was asked for a run. The folder, the engine and the app saw nothing.
	if want := "opencode:glm run"; strings.Join(g.pace.asked, ",") != want {
		t.Fatalf("%q", g.pace.asked)
	}
	if files, _ := os.ReadDir(g.dir); len(files) != 0 || len(g.e.List(false, "")) != 0 || len(g.frames) != 0 {
		t.Fatalf("%d files, %d frames", len(files), len(g.frames))
	}
	// A body that the start refuses gives problems, and a held account gives no allowed start.
	g.pace.holds["opencode:glm"] = wire.PaceHold{Account: "opencode-9c4e", State: wire.PaceAhead, Until: &t2, Text: "ahead"}
	s := startOf()
	s.Slots = 0
	p = g.e.Preview(s)
	if p.Allowed != 0 || p.Hold == nil || p.Hold.Text != "ahead" || len(p.Problems) != 2 || p.Problems[1] != "slots must be 1 to 8." ||
		p.Lines[5] != "  pace     held: ahead" || p.Lines[3] != "  workers  subagents of the conductor · slots 0 (pace holds the new starts until "+t2.Local().Format("15:04")+")" {
		t.Fatalf("%+v %q", p, p.Lines)
	}
	// With no account, the pace holds nothing and is not asked.
	g.pace.asked = nil
	s.Conductor.Account, s.Slots = "", 4
	if p = g.e.Preview(s); p.Allowed != 4 || p.Account != "" || len(g.pace.asked) != 0 || p.Lines[5] != "  pace     no account: the conductor session has no account, so the pace holds nothing" {
		t.Fatalf("%+v %q", p, p.Lines)
	}
}

func TestNextStartsReadyTicketsUpToTheSlots(t *testing.T) {
	g := newRig(t)
	s := startOf(openTickets(3)...)
	s.Slots = 2
	if _, err := g.e.Start(s, you); err != nil {
		t.Fatal(err)
	}
	// Two slots start the first two tickets of the plan. The third is ready, but all slots are in use.
	g.now = t1
	next, err := g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{Session: "ses_1"}, bot)
	if err != nil || keys(next.Start, func(i wire.ConductStartItem) string { return i.Key }) != "OVERSIRE-1070,OVERSIRE-1071" ||
		keys(next.Held, func(h wire.ConductHeld) string { return h.Key + ":" + h.Why }) != "OVERSIRE-1072:slots" || next.Running != 2 || next.Slots != 2 || next.Allowed != 2 ||
		next.Waits != 0 || next.Done || next.Paused || next.Stopped || next.Forecast != nil || len(next.Starting) != 0 {
		t.Fatalf("%+v %v", next, err)
	}
	item := next.Start[0]
	if item.Title != "Ticket 0" || item.Kind != wire.ConductSubagent || !reflect.DeepEqual(item.Repos, []string{"oversire"}) || item.Prompt != "" || item.Note != "" ||
		item.Group != "/Users/fritz/Projects/oversire-workspace/.wt/oversire-1070" || item.Branch != "oversire-1070" {
		t.Fatalf("%+v", item)
	}
	// The claims are in the record: the state, the group, the account, the time, and the line of the log.
	got := g.get(t, "r-4a44bd")
	if w := got.Tickets[0]; w.State != wire.WorkerStarting || w.Group != item.Group || w.Branch != item.Branch || w.Account != "opencode:glm" ||
		w.Started == nil || !w.Started.Equal(t1) || w.Kind != wire.ConductSubagent || got.Tickets[2].State != wire.WorkerOpen {
		t.Fatalf("%+v", w)
	}
	if k := kinds(got); k != "conduct.started,conduct.worker_started,conduct.worker_started" || got.Log[1].Key != "OVERSIRE-1070" ||
		got.Log[1].Text != "OVERSIRE-1070 started (subagent)." || got.Log[1].Actor != "claude/s1" || !got.Updated.Equal(t1) || len(g.frames) != 2 {
		t.Fatalf("%v %+v %d frames", k, got.Log, len(g.frames))
	}
	// A restart keeps the claims. The claimed tickets wait for a worker: a second call starts nothing more
	// and saves nothing.
	g.open()
	g.now = t2
	next, err = g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, bot)
	if err != nil || len(next.Start) != 0 || strings.Join(next.Starting, ",") != "OVERSIRE-1070,OVERSIRE-1071" || len(next.Held) != 1 ||
		len(g.frames) != 2 || !g.get(t, "r-4a44bd").Updated.Equal(t1) {
		t.Fatalf("%+v %v %d frames", next, err, len(g.frames))
	}
	// A bound worker holds its slot from the claim until its report.
	if _, err = g.e.PatchWorker("r-4a44bd", "OVERSIRE-1070", wire.ConductWorkerPatch{State: wire.WorkerWorking, Subagent: "child-1"}, bot); err != nil {
		t.Fatal(err)
	}
	next, err = g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, bot)
	if err != nil || len(next.Start) != 0 || next.Running != 2 || strings.Join(next.Starting, ",") != "OVERSIRE-1071" || len(next.Held) != 1 {
		t.Fatalf("%+v %v", next, err)
	}
}

func TestNextWaitsForBlockersToMerge(t *testing.T) {
	g := newRig(t)
	tickets := openTickets(2)
	tickets[1].Blockers = []string{"OVERSIRE-1070"}
	started(t, g, tickets...)
	// The blocked ticket waits on its blocker; the other starts.
	next, err := g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you)
	if err != nil || len(next.Start) != 1 || next.Waits != 1 {
		t.Fatalf("%+v %v", next, err)
	}
	// A reported blocker does not free its ticket. A merged or skipped one does.
	for _, c := range []struct {
		state  wire.ConductWorkerState
		starts int
	}{{wire.WorkerReported, 0}, {wire.WorkerMerged, 1}, {wire.WorkerSkipped, 1}} {
		g.e.mu.Lock()
		g.e.runs["r-4a44bd"].Tickets[0].State = c.state
		g.e.runs["r-4a44bd"].Tickets[1].State = wire.WorkerOpen // each case starts from the same record
		g.e.mu.Unlock()
		if next, err = g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you); err != nil || len(next.Start) != c.starts || next.Waits != 1-c.starts {
			t.Fatalf("%s: %+v %v", c.state, next, err)
		}
	}
	// An unknown run is not found. A run in finishing gets no new start. A done run answers done, and a stopped run
	// answers stopped; each with empty lists.
	if _, err = g.e.Next(context.Background(), "r-nope", wire.ConductNextRequest{}, you); !server.NotFound.Of(err) || err.Error() != "There is no run r-nope." {
		t.Fatalf("%v", err)
	}
	g.e.mu.Lock()
	g.e.runs["r-4a44bd"].State = wire.ConductFinishing
	g.e.mu.Unlock()
	if _, err = g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you); !server.Conflict.Of(err) || err.Error() != "The run is finishing. No new start." {
		t.Fatalf("%v", err)
	}
	g.e.mu.Lock()
	g.e.runs["r-4a44bd"].State, g.e.runs["r-4a44bd"].Tickets[1].State = wire.ConductDone, wire.WorkerMerged
	g.e.mu.Unlock()
	if next, err = g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you); err != nil || !next.Done || next.Stopped || next.Waits != 0 ||
		next.Start == nil || next.Held == nil || next.Starting == nil {
		t.Fatalf("%+v %v", next, err)
	}
	g.e.mu.Lock()
	g.e.runs["r-4a44bd"].State, g.e.runs["r-4a44bd"].Tickets[1].State = wire.ConductStopped, wire.WorkerOpen
	g.e.mu.Unlock()
	if next, err = g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you); err != nil || next.Done || !next.Stopped || next.Waits != 0 {
		t.Fatalf("%+v %v", next, err)
	}
}

func TestNextKeepsOutsideBlockers(t *testing.T) {
	g := newRig(t)
	tickets := openTickets(1)
	tickets[0].External = []string{"OVERSIRE-1040"}
	started(t, g, tickets...)
	// A blocker outside the run holds the ticket, and a missing map keeps the stored list.
	next, err := g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you)
	if err != nil || len(next.Start) != 0 || next.Waits != 1 || !reflect.DeepEqual(g.get(t, "r-4a44bd").Tickets[0].External, []string{"OVERSIRE-1040"}) {
		t.Fatalf("%+v %v", next, err)
	}
	// The last scope read says that the blocker closed: the stored list changes, and the ticket starts.
	next, err = g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{External: map[string][]string{"OVERSIRE-1070": {}}}, you)
	if err != nil || len(next.Start) != 1 || next.Waits != 0 || !reflect.DeepEqual(g.get(t, "r-4a44bd").Tickets[0].External, []string{}) {
		t.Fatalf("%+v %v", next, err)
	}
	// A key that the run does not have changes nothing.
	g.e.mu.Lock()
	g.e.runs["r-4a44bd"].Tickets[0].State = wire.WorkerOpen
	g.e.mu.Unlock()
	frames := len(g.frames)
	if next, err = g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{External: map[string][]string{"OVERSIRE-9": {"X"}}}, you); err != nil || len(next.Start) != 1 || len(g.frames) != frames+1 {
		t.Fatalf("%+v %v", next, err)
	}
	if ext := g.get(t, "r-4a44bd").Tickets[0].External; ext == nil || len(ext) != 0 {
		t.Fatalf("the outside blockers of the ticket changed: %q", ext)
	}
}

func TestNextHoldsByThePace(t *testing.T) {
	g := newRig(t)
	s := startOf(openTickets(2)...)
	s.Conductor.Session = "" // the app launched the conductor: the run has no conductor session yet
	if _, err := g.e.Start(s, you); err != nil {
		t.Fatal(err)
	}
	until := t0.Add(2 * time.Hour)
	g.pace = &fakePacer{holds: map[string]wire.PaceHold{"opencode:glm": {Account: "opencode-9c4e", Harness: "opencode", State: wire.PaceAtReserve, Until: &until, Text: "at the reserve"}}}
	g.open()
	// The conductor session is bound by the first call of a conductor that the app launched: the record says so.
	next, err := g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{Session: "ses_new"}, you)
	if err != nil || len(next.Start) != 0 || len(next.Held) != 2 || next.Waits != 0 {
		t.Fatalf("%+v %v", next, err)
	}
	if h := next.Held[0]; h.Key != "OVERSIRE-1070" || h.Why != "pace" || h.Until == nil || !h.Until.Equal(until) || h.Account != "opencode-9c4e" {
		t.Fatalf("%+v", h)
	}
	if next.Running != 0 || next.Slots != 4 || next.Allowed != 0 || next.Forecast != nil {
		t.Fatalf("%+v", next)
	}
	// The pace was asked for the account of the conductor, for a run; the session was bound; the hold saved nothing.
	if strings.Join(g.pace.asked, ",") != "opencode:glm run" || g.get(t, "r-4a44bd").Conductor.Session != "ses_new" || len(g.frames) != 2 {
		t.Fatalf("%q %d frames", g.pace.asked, len(g.frames))
	}
	// A session worker asks the pace for the account of its agent.
	g.e.mu.Lock()
	g.e.runs["r-4a44bd"].Workers, g.e.runs["r-4a44bd"].AgentAccount = wire.ConductSession, "codex:glm"
	g.e.mu.Unlock()
	g.pace.asked = nil
	if next, _ = g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you); len(next.Start) != 2 || strings.Join(g.pace.asked, ",") != "codex:glm run" {
		t.Fatalf("%+v %q", next, g.pace.asked)
	}
}

func TestNextAllowedIsTheRunningCountWhenHeld(t *testing.T) {
	g := newRig(t)
	started(t, g, openTickets(3)...)
	g.pace = &fakePacer{holds: map[string]wire.PaceHold{"opencode:glm": {Account: "opencode-9c4e", State: wire.PaceAhead}}}
	g.open()
	// Two tickets hold a slot. A held account lets them go on and starts nothing: Allowed is the count of the
	// running workers.
	g.e.mu.Lock()
	g.e.runs["r-4a44bd"].Tickets[0].State, g.e.runs["r-4a44bd"].Tickets[1].State = wire.WorkerWorking, wire.WorkerParked
	g.e.mu.Unlock()
	next, err := g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you)
	if err != nil || next.Running != 2 || next.Allowed != 2 || len(next.Start) != 0 || keys(next.Held, func(h wire.ConductHeld) string { return h.Key + ":" + h.Why }) != "OVERSIRE-1072:pace" {
		t.Fatalf("%+v %v", next, err)
	}
	// The same run with no hold: Allowed is the slots, and a free slot starts the third ticket.
	g.pace.holds = map[string]wire.PaceHold{}
	if next, err = g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you); err != nil || next.Running != 3 || next.Allowed != 4 || len(next.Start) != 1 {
		t.Fatalf("%+v %v", next, err)
	}
}

func TestNextHoldsWhenPaused(t *testing.T) {
	g := newRig(t)
	started(t, g, openTickets(1)...)
	if _, err := g.e.Pause("r-4a44bd", you); err != nil {
		t.Fatal(err)
	}
	next, err := g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you)
	if err != nil || len(next.Start) != 0 || !next.Paused || len(next.Held) != 1 || next.Held[0].Why != "paused" || next.Held[0].Until != nil {
		t.Fatalf("%+v %v", next, err)
	}
	if _, err = g.e.Resume("r-4a44bd", you); err != nil {
		t.Fatal(err)
	}
	if next, _ = g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you); len(next.Start) != 1 || len(next.Held) != 0 {
		t.Fatalf("%+v", next)
	}
}

func TestNextSaysDoneWhenAllMerged(t *testing.T) {
	g := newRig(t)
	started(t, g, openTickets(3)...)
	// The three tickets merged in 30, 50 and 40 minutes: the median is 40 min.
	for i, mins := range []int{30, 50, 40} {
		at := t0.Add(time.Duration(mins) * time.Minute)
		g.e.mu.Lock()
		w := &g.e.runs["r-4a44bd"].Tickets[i]
		w.State, w.Started, w.Merged = wire.WorkerMerged, &t0, &at
		g.e.mu.Unlock()
	}
	next, err := g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you)
	if err != nil || !next.Done || next.Forecast != nil || next.Running != 0 {
		t.Fatalf("%+v %v", next, err)
	}
	// A fourth ticket, not merged: the forecast counts it, at the median time and the allowed slots.
	fourth := openTickets(4)[3]
	g.e.mu.Lock()
	g.e.runs["r-4a44bd"].Tickets = append(g.e.runs["r-4a44bd"].Tickets, fourth)
	g.e.mu.Unlock()
	g.now = t1
	next, err = g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you)
	if err != nil || next.Done || next.Forecast == nil || next.Forecast.Remaining != 1 || next.Forecast.MedianSec != 2400 || next.Forecast.Allowed != 4 ||
		!next.Forecast.Done.Equal(t1.Add(10*time.Minute)) || next.Forecast.Text != "About 10 m: 1 ticket left, 40 m each, 4 slots." {
		t.Fatalf("%+v %v", next, err)
	}
	// The forecast is for the answer: the record keeps none.
	if got := g.get(t, "r-4a44bd"); got.Forecast != nil {
		t.Fatalf("the record keeps a forecast: %+v", got.Forecast)
	}
	// The reads of the routes fill it (forecastOf), with the allowed slots of the pace.
	stored := g.get(t, "r-4a44bd")
	if f := g.e.forecastOf(&stored); f == nil || f.Text != next.Forecast.Text {
		t.Fatalf("%+v", f)
	}
}

// doneReport is the report of the canvas: one repo, one test command, one difference, five shots.
var doneReport = wire.ConductReport{Verdict: "done", Commits: map[string]string{"oversire": "2dffa53"},
	Tests: []wire.ConductTest{{Cmd: "swift test --filter PlanMapViewTests", Passed: 14}}, Differs: []wire.ConductDiffer{{File: "plan_view.swift", Why: "It moved."}}, Shots: 5, Open: []string{}}

// OVERSIRE-1156: a report moves a ticket that holds a slot to reported: its slot is free again, and the run keeps
// the report with the time and the line of the log.
func TestReportFreesTheSlot(t *testing.T) {
	g := newRig(t)
	s := startOf(openTickets(2)...)
	s.Slots = 1
	if _, err := g.e.Start(s, you); err != nil {
		t.Fatal(err)
	}
	next, err := g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you)
	if err != nil || len(next.Start) != 1 || keys(next.Held, func(h wire.ConductHeld) string { return h.Key + ":" + h.Why }) != "OVERSIRE-1071:slots" {
		t.Fatalf("%+v %v", next, err)
	}
	g.now = t1
	r, err := g.e.Report("r-4a44bd", "OVERSIRE-1070", doneReport, bot)
	if w := r.Tickets[0]; err != nil || w.State != wire.WorkerReported || w.Report == nil || w.Report.Commits["oversire"] != "2dffa53" || w.Reported == nil || !w.Reported.Equal(t1) {
		t.Fatalf("%+v %v", w, err)
	}
	if l := r.Log[len(r.Log)-1]; kinds(r) != "conduct.started,conduct.worker_started,conduct.worker_reported" || l.Key != "OVERSIRE-1070" ||
		l.Text != "OVERSIRE-1070 reported done." || l.Actor != "claude/s1" || l.ActorType != wire.ActorAgent {
		t.Fatalf("%v %+v", kinds(r), r.Log)
	}
	// The slot is free again: the next call starts the second ticket. A restart keeps the report.
	g.open()
	g.now = t2
	if next, err = g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you); err != nil || len(next.Start) != 1 || next.Start[0].Key != "OVERSIRE-1071" || next.Running != 1 {
		t.Fatalf("%+v %v", next, err)
	}
	if w := g.get(t, "r-4a44bd").Tickets[0]; w.State != wire.WorkerReported || w.Report == nil || !w.Reported.Equal(t1) {
		t.Fatalf("%+v", w)
	}
}

func TestReportRefusesATicketThatDidNotStart(t *testing.T) {
	g := newRig(t)
	tickets := openTickets(3)
	tickets[2].Blockers = []string{"OVERSIRE-1070"} // the third ticket waits for its blocker: it does not start
	started(t, g, tickets...)
	if _, err := g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you); err != nil {
		t.Fatal(err)
	}
	// A ticket that starts reports blocked.
	blocked := doneReport
	blocked.Verdict = "blocked"
	if r, err := g.e.Report("r-4a44bd", "OVERSIRE-1071", blocked, bot); err != nil || r.Tickets[1].State != wire.WorkerBlocked {
		t.Fatalf("%+v %v", r.Tickets, err)
	}
	for _, c := range []struct {
		key  string
		kind server.RefusalKind
		text string
	}{
		{"OVERSIRE-1072", server.Conflict, "The ticket OVERSIRE-1072 is open. It cannot report."},
		{"OVERSIRE-1071", server.Conflict, "The ticket OVERSIRE-1071 is blocked. It cannot report."},
		{"OVERSIRE-9", server.NotFound, "The run r-4a44bd has no ticket OVERSIRE-9."},
	} {
		if r, err := g.e.Report("r-4a44bd", c.key, doneReport, you); r.ID != "" || !c.kind.Of(err) || err.Error() != c.text {
			t.Errorf("%s: %+v %v", c.key, r.ID, err)
		}
	}
	if _, err := g.e.Report("r-nope", "OVERSIRE-1070", doneReport, you); !server.NotFound.Of(err) || err.Error() != "There is no run r-nope." {
		t.Fatalf("%v", err)
	}
	// A refusal changes nothing and tells nothing: the blocked report of the first call stays.
	if len(g.frames) != 3 || g.get(t, "r-4a44bd").Tickets[1].State != wire.WorkerBlocked {
		t.Fatalf("%d frames %+v", len(g.frames), g.get(t, "r-4a44bd").Tickets[1])
	}
}

func TestReportRefusesABadVerdict(t *testing.T) {
	g := newRig(t)
	started(t, g, openTickets(1)...)
	// The verdict comes first: an open ticket gives the bad verdict, not its state.
	if r, err := g.e.Report("r-4a44bd", "OVERSIRE-1070", wire.ConductReport{Verdict: "pass"}, you); r.ID != "" || !server.Invalid.Of(err) || err.Error() != "The verdict is done or blocked." {
		t.Fatalf("%+v %v", r.ID, err)
	}
	if len(g.frames) != 1 {
		t.Fatalf("a refused report told the app: %d frames", len(g.frames))
	}
}

// OVERSIRE-1156: the daemon binds a worker to its ticket by the key of its group, as the pace gate does.
func TestBindByKeyMovesTheWorker(t *testing.T) {
	g := newRig(t)
	started(t, g, openTickets(2)...)
	if _, err := g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you); err != nil {
		t.Fatal(err)
	}
	system := server.Who{Type: wire.ActorSystem}
	// A bind with no state moves a starting ticket to working. The key can be in lower case.
	r, ok, err := g.e.BindByKey("oversire-1070", wire.ConductWorkerPatch{Subagent: "child-1"}, system)
	if w := r.Tickets[0]; err != nil || !ok || r.ID != "r-4a44bd" || w.State != wire.WorkerWorking || w.Subagent != "child-1" {
		t.Fatalf("%+v %v %v", w, ok, err)
	}
	// A park gives the wake time; a go takes it and keeps the fields.
	until := t1
	if r, ok, err = g.e.BindByKey("OVERSIRE-1070", wire.ConductWorkerPatch{State: wire.WorkerParked, Until: &until}, system); err != nil || !ok || r.Tickets[0].Until == nil || !r.Tickets[0].Until.Equal(t1) {
		t.Fatalf("%+v %v %v", r.Tickets[0], ok, err)
	}
	frames := len(g.frames)
	go_ := wire.ConductWorkerPatch{State: wire.WorkerWorking, Subagent: "child-1"}
	if r, ok, err = g.e.BindByKey("OVERSIRE-1070", go_, system); err != nil || !ok || r.Tickets[0].Until != nil || r.Tickets[0].Subagent != "child-1" || len(g.frames) != frames+1 {
		t.Fatalf("%+v %v %v %d frames", r.Tickets[0], ok, err, len(g.frames))
	}
	// The same patch again changes nothing: it saves nothing and tells nothing. A move that the patch refuses is
	// the refusal of PatchWorker.
	if r, ok, err = g.e.BindByKey("OVERSIRE-1070", go_, system); err != nil || !ok || len(g.frames) != frames+1 {
		t.Fatalf("%v %v %d frames", ok, err, len(g.frames))
	}
	if _, ok, err = g.e.BindByKey("OVERSIRE-1071", wire.ConductWorkerPatch{State: wire.WorkerParked}, system); ok || !server.Conflict.Of(err) || err.Error() != "The ticket OVERSIRE-1071 is starting. It cannot become parked." {
		t.Fatalf("%v %v", ok, err)
	}
}

func TestBindByKeyWithNoRunIsFalse(t *testing.T) {
	g := newRig(t, run("r-a", wire.ConductRunning, t0))
	p := wire.ConductWorkerPatch{State: wire.WorkerWorking}
	// A key of no open run gives false with no error.
	if r, ok, err := g.e.BindByKey("OVERSIRE-9", p, you); err != nil || ok || r.ID != "" {
		t.Fatalf("%+v %v %v", r.ID, ok, err)
	}
	// A ticket that holds no slot does not count, and a closed run does not count.
	g.e.mu.Lock()
	g.e.runs["r-a"].Tickets[0].State = wire.WorkerOpen
	g.e.mu.Unlock()
	if _, ok, err := g.e.BindByKey("OVERSIRE-1068", p, you); err != nil || ok {
		t.Fatalf("%v %v", ok, err)
	}
	g.e.mu.Lock()
	g.e.runs["r-a"].Tickets[0].State, g.e.runs["r-a"].State = wire.WorkerWorking, wire.ConductStopped
	g.e.mu.Unlock()
	if _, ok, err := g.e.BindByKey("OVERSIRE-1068", p, you); err != nil || ok || len(g.frames) != 0 {
		t.Fatalf("%v %v %d frames", ok, err, len(g.frames))
	}
}

func TestPatchWorkerMovesTheState(t *testing.T) {
	g := newRig(t)
	started(t, g, openTickets(2)...)
	if _, err := g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you); err != nil {
		t.Fatal(err)
	}
	// A subagent is bound at its start: starting to working, with its harness and model.
	g.now = t1
	r, err := g.e.PatchWorker("r-4a44bd", "OVERSIRE-1070", wire.ConductWorkerPatch{State: wire.WorkerWorking, Subagent: "child-1", Harness: "opencode", Model: "glm-5.4", Account: "opencode:glm"}, bot)
	if w := r.Tickets[0]; err != nil || w.State != wire.WorkerWorking || w.Subagent != "child-1" || w.Harness != "opencode" || w.Model != "glm-5.4" || w.Group == "" {
		t.Fatalf("%+v %v", w, err)
	}
	// Parked until a time, then working again: the wake time goes, the note stays.
	until := t2
	if r, err = g.e.PatchWorker("r-4a44bd", "OVERSIRE-1070", wire.ConductWorkerPatch{State: wire.WorkerParked, Until: &until, Note: "at the reserve"}, you); err != nil ||
		r.Tickets[0].Until == nil || !r.Tickets[0].Until.Equal(t2) || r.Tickets[0].Note != "at the reserve" {
		t.Fatalf("%+v %v", r.Tickets[0], err)
	}
	if r, err = g.e.PatchWorker("r-4a44bd", "OVERSIRE-1070", wire.ConductWorkerPatch{State: wire.WorkerWorking}, you); err != nil || r.Tickets[0].Until != nil ||
		r.Tickets[0].Subagent != "child-1" || r.Tickets[0].Note != "at the reserve" {
		t.Fatalf("%+v %v", r.Tickets[0], err)
	}
	// A release after a failed group: the ticket is open again with the reason, and the claim set nothing that stays.
	if r, err = g.e.PatchWorker("r-4a44bd", "OVERSIRE-1071", wire.ConductWorkerPatch{State: wire.WorkerOpen, Note: "the group did not form"}, you); err != nil {
		t.Fatal(err)
	}
	if w := r.Tickets[1]; w.State != wire.WorkerOpen || w.Note != "the group did not form" || w.Group != "" || w.Branch != "" || w.Started != nil || w.Account != "" {
		t.Fatalf("%+v", w)
	}
	if len(g.frames) != 6 || !g.get(t, "r-4a44bd").Updated.Equal(t1) {
		t.Fatalf("%d frames", len(g.frames))
	}
}

func TestPatchWorkerRefusesABadMove(t *testing.T) {
	g := newRig(t)
	tickets := openTickets(2)
	tickets[1].Blockers = []string{"OVERSIRE-1070"} // the second ticket stays open: its blocker is not merged
	started(t, g, tickets...)
	if _, err := g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		run, key string
		p        wire.ConductWorkerPatch
		kind     server.RefusalKind
		text     string
	}{
		{"r-4a44bd", "OVERSIRE-1071", wire.ConductWorkerPatch{State: wire.WorkerWorking}, server.Conflict, "The ticket OVERSIRE-1071 is open. It cannot become working."},
		{"r-4a44bd", "OVERSIRE-1070", wire.ConductWorkerPatch{State: wire.WorkerParked}, server.Conflict, "The ticket OVERSIRE-1070 is starting. It cannot become parked."},
		{"r-4a44bd", "OVERSIRE-9", wire.ConductWorkerPatch{}, server.NotFound, "The run r-4a44bd has no ticket OVERSIRE-9."},
		{"r-nope", "OVERSIRE-1070", wire.ConductWorkerPatch{}, server.NotFound, "There is no run r-nope."},
	} {
		if r, err := g.e.PatchWorker(c.run, c.key, c.p, you); r.ID != "" || !c.kind.Of(err) || err.Error() != c.text {
			t.Errorf("%s %s: %+v %v", c.run, c.key, r.ID, err)
		}
	}
	// A refusal changes nothing and tells nothing.
	if len(g.frames) != 2 || g.get(t, "r-4a44bd").Tickets[1].State != wire.WorkerOpen {
		t.Fatalf("%d frames", len(g.frames))
	}
}

// reported puts tickets in the state reported, as the report of their workers does (OVERSIRE-1156).
func reported(g *rig, id string, keys ...string) {
	g.e.mu.Lock()
	defer g.e.mu.Unlock()
	for i := range g.e.runs[id].Tickets {
		if slices.Contains(keys, g.e.runs[id].Tickets[i].Key) {
			g.e.runs[id].Tickets[i].State = wire.WorkerReported
		}
	}
}

func TestMergedFreesTheTicket(t *testing.T) {
	ctx := context.Background()
	g := newRig(t)
	tickets := openTickets(3)
	tickets[1].Blockers = []string{"OVERSIRE-1070"}
	started(t, g, tickets...)
	reported(g, "r-4a44bd", "OVERSIRE-1070")
	// A merge with a state that is not known changes nothing.
	if r, err := g.e.Merged("r-4a44bd", "OVERSIRE-1070", wire.ConductMerge{State: "done"}, you); r.ID != "" || !server.Invalid.Of(err) ||
		err.Error() != `The merge state "done" is not merged, conflict or gateFailed.` || len(g.frames) != 1 {
		t.Fatalf("%v %d frames", err, len(g.frames))
	}
	if _, err := g.e.Merged("r-nope", "OVERSIRE-1070", wire.ConductMerge{State: "merged"}, you); !server.NotFound.Of(err) || err.Error() != "There is no run r-nope." {
		t.Fatalf("%v", err)
	}
	// The ticket merges: its state, the time, and the merge on the ticket. The line names the agent that merged.
	g.now = t1
	m := wire.ConductMerge{State: "merged", Commits: map[string]string{"oversire": "9a1c7e2"}}
	r, err := g.e.Merged("r-4a44bd", "OVERSIRE-1070", m, bot)
	if w := r.Tickets[0]; err != nil || w.State != wire.WorkerMerged || w.Merged == nil || !w.Merged.Equal(t1) || w.Merge == nil ||
		!w.Merge.At.Equal(t1) || w.Merge.State != "merged" || !reflect.DeepEqual(w.Merge.Commits, m.Commits) {
		t.Fatalf("%+v %v", w, err)
	}
	if l := r.Log[len(r.Log)-1]; kinds(r) != "conduct.started,conduct.merged" || l.Kind != wire.KindConductMerged || l.Key != "OVERSIRE-1070" ||
		l.Actor != "claude/s1" || l.ActorType != wire.ActorAgent || l.Text != "OVERSIRE-1070 merged into epic-4a44bd: oversire 9a1c7e2." || len(g.frames) != 2 {
		t.Fatalf("%+v %d frames", l, len(g.frames))
	}
	// The ticket frees its dependent, which starts now.
	next, err := g.e.Next(ctx, "r-4a44bd", wire.ConductNextRequest{}, you)
	if err != nil || keys(next.Start, func(i wire.ConductStartItem) string { return i.Key }) != "OVERSIRE-1071,OVERSIRE-1072" {
		t.Fatalf("%+v %v", next.Start, err)
	}
	// A gate 2 that ran is on the merge, and its tests are on the line.
	m.Gate = &wire.ConductGate{Gate: 2, State: "passed", Runs: []wire.ConductGateRun{{Passed: 31}, {Passed: 3}}}
	g.now = t2
	reported(g, "r-4a44bd", "OVERSIRE-1071")
	if r, err = g.e.Merged("r-4a44bd", "OVERSIRE-1071", m, you); err != nil || r.Log[len(r.Log)-1].Text != "OVERSIRE-1071 merged into epic-4a44bd: oversire 9a1c7e2. Gate 2 passed (34 tests)." ||
		r.Tickets[1].Merge.Gate.Gate != 2 {
		t.Fatalf("%+v %v", r.Log, err)
	}
	// A ticket that did not report, or that merged already, refuses.
	for _, c := range []struct {
		key, text string
		kind      server.RefusalKind
	}{
		{"OVERSIRE-1072", "The ticket OVERSIRE-1072 is starting. Only a ticket that reported merges.", server.Conflict},
		{"OVERSIRE-1070", "The ticket OVERSIRE-1070 is merged. Only a ticket that reported merges.", server.Conflict},
		{"OVERSIRE-9", "The run r-4a44bd has no ticket OVERSIRE-9.", server.NotFound},
	} {
		if r, err := g.e.Merged("r-4a44bd", c.key, m, you); r.ID != "" || !c.kind.Of(err) || err.Error() != c.text {
			t.Errorf("%s: %+v %v", c.key, r.ID, err)
		}
	}
	// A run that ended refuses the merge.
	if _, err := g.e.Stop("r-4a44bd", you); err != nil {
		t.Fatal(err)
	}
	if _, err := g.e.Merged("r-4a44bd", "OVERSIRE-1072", m, you); !server.Conflict.Of(err) || err.Error() != "The run is stopped." {
		t.Fatalf("%v", err)
	}
}

func TestMergedConflictKeepsTheTicketReported(t *testing.T) {
	g := newRig(t)
	started(t, g, openTickets(2)...)
	reported(g, "r-4a44bd", "OVERSIRE-1070")
	g.now = t1
	m := wire.ConductMerge{State: "conflict", Commits: map[string]string{"oversire": "e44a10b"}, Conflicts: []string{"cli/conduct/engine.go"}}
	r, err := g.e.Merged("r-4a44bd", "OVERSIRE-1070", m, bot)
	// The ticket stays reported with its merge. The run goes on.
	if w := r.Tickets[0]; err != nil || w.State != wire.WorkerReported || w.Merged != nil || w.Merge == nil || w.Merge.State != "conflict" ||
		!reflect.DeepEqual(w.Merge.Conflicts, m.Conflicts) || !reflect.DeepEqual(w.Merge.Commits, m.Commits) || r.State != wire.ConductRunning {
		t.Fatalf("%+v %v", w, err)
	}
	// The line has no kind: a conflict is not an event.
	if l := r.Log[len(r.Log)-1]; kinds(r) != "conduct.started," || l.Key != "OVERSIRE-1070" ||
		l.Text != "OVERSIRE-1070: merge conflict in cli/conduct/engine.go. Fix the run worktree, then merge OVERSIRE-1070 again." {
		t.Fatalf("%+v", r.Log)
	}
	// The fix merges: the same ticket merges, and the conflict goes from its merge.
	m.State, m.Conflicts = "merged", nil
	if r, err = g.e.Merged("r-4a44bd", "OVERSIRE-1070", m, bot); err != nil || r.Tickets[0].State != wire.WorkerMerged || r.Tickets[0].Merge.State != "merged" {
		t.Fatalf("%+v %v", r.Tickets[0], err)
	}
}

func TestGateFailurePausesAndAMergeResumes(t *testing.T) {
	ctx := context.Background()
	g := newRig(t)
	started(t, g, openTickets(2)...)
	reported(g, "r-4a44bd", "OVERSIRE-1070")
	g.now = t1
	r, err := g.e.Merged("r-4a44bd", "OVERSIRE-1070", wire.ConductMerge{State: "gateFailed", Commits: map[string]string{"oversire": "5c8f0d1"},
		Gate: &wire.ConductGate{Gate: 2, State: "failed"}}, bot)
	// The merge commit stays on the ticket, the ticket stays reported, and the run pauses with the reason.
	if w := r.Tickets[0]; err != nil || r.State != wire.ConductPaused || r.Reason != "Gate 2 failed after OVERSIRE-1070. Fix the run branch, then merge OVERSIRE-1070 again." ||
		w.State != wire.WorkerReported || w.Merged != nil || w.Merge == nil || w.Merge.State != "gateFailed" || w.Merge.Commits["oversire"] != "5c8f0d1" {
		t.Fatalf("%+v %v", w, err)
	}
	if l := r.Log[len(r.Log)-1]; l.Kind != wire.KindConductPaused || l.Key != "OVERSIRE-1070" || l.Actor != "claude/s1" || l.Text != r.Reason {
		t.Fatalf("%+v", l)
	}
	// No new start while the run is paused: the other ticket is held with the reason paused.
	next, err := g.e.Next(ctx, "r-4a44bd", wire.ConductNextRequest{}, you)
	if err != nil || len(next.Start) != 0 || !next.Paused || keys(next.Held, func(h wire.ConductHeld) string { return h.Key + ":" + h.Why }) != "OVERSIRE-1071:paused" {
		t.Fatalf("%+v %v", next, err)
	}
	// A restart keeps the pause. The fixed merge passes: the ticket merges, and the run goes on.
	g.open()
	g.now = t2
	if r, err = g.e.Merged("r-4a44bd", "OVERSIRE-1070", wire.ConductMerge{State: "merged", Commits: map[string]string{"oversire": "5c8f0d1"}}, bot); err != nil ||
		r.State != wire.ConductRunning || r.Reason != "" || r.Tickets[0].State != wire.WorkerMerged {
		t.Fatalf("%+v %v", r.State, err)
	}
	if k := kinds(r); k != "conduct.started,conduct.paused,conduct.merged,conduct.resumed" || r.Log[3].Text != "Run resumed: gate 2 passed after OVERSIRE-1070." ||
		r.Log[3].ActorType != wire.ActorAgent {
		t.Fatalf("%v %+v", k, r.Log)
	}
	// The pause of a person stays: a merge does not resume it. A merge with no commit names the ticket and the
	// branch only.
	reported(g, "r-4a44bd", "OVERSIRE-1071")
	if _, err = g.e.Pause("r-4a44bd", you); err != nil {
		t.Fatal(err)
	}
	g.now = t2.Add(time.Minute)
	if r, err = g.e.Merged("r-4a44bd", "OVERSIRE-1071", wire.ConductMerge{State: "merged"}, you); err != nil || r.State != wire.ConductPaused || r.Reason != "Paused by you." ||
		strings.Count(kinds(r), "conduct.resumed") != 1 || r.Log[len(r.Log)-1].Text != "OVERSIRE-1071 merged into epic-4a44bd." {
		t.Fatalf("%s %s %v %v", r.State, r.Reason, err, r.Log[len(r.Log)-1])
	}
}

func TestFinishedWaitingLogsTheOutcome(t *testing.T) {
	ctx := context.Background()
	g := newRig(t)
	started(t, g, openTickets(1)...)
	reported(g, "r-4a44bd", "OVERSIRE-1070")
	if _, err := g.e.Merged("r-4a44bd", "OVERSIRE-1070", wire.ConductMerge{State: "merged"}, you); err != nil {
		t.Fatal(err)
	}
	// The begin moves the run to finishing and saves no finish. The line has no kind.
	g.now = t1
	r, err := g.e.Finished("r-4a44bd", wire.ConductFinish{Begin: true}, bot)
	if l := r.Log[len(r.Log)-1]; err != nil || r.State != wire.ConductFinishing || r.Finish != nil || l.Text != "Gate 3 starts." || kinds(r) != "conduct.started,conduct.merged," {
		t.Fatalf("%s %+v %v %v", r.State, r.Finish, l, err)
	}
	if _, err = g.e.Next(ctx, "r-4a44bd", wire.ConductNextRequest{}, you); !server.Conflict.Of(err) || err.Error() != "The run is finishing. No new start." {
		t.Fatalf("%v", err)
	}
	// A failed gate 3 moves the run to waiting with its reason. The line makes the conduct.finished row.
	g.now = t2
	failed := &wire.ConductGate{Gate: 3, State: "failed"}
	if r, err = g.e.Finished("r-4a44bd", wire.ConductFinish{Gate: failed}, you); err != nil || r.State != wire.ConductWaiting || r.Ended != nil ||
		r.Reason != "Gate 3 failed. Fix the run branch, then run conduct finish again." || r.Finish == nil || !reflect.DeepEqual(r.Finish.Gate, failed) || !r.Finish.At.Equal(t2) {
		t.Fatalf("%s %s %+v %v", r.State, r.Reason, r.Finish, err)
	}
	if l := r.Log[len(r.Log)-1]; l.Kind != wire.KindConductFinished || l.Text != "Gate 3 failed. The run waits for a fix." || l.ActorType != wire.ActorHuman {
		t.Fatalf("%+v", l)
	}
	// A conflict with main is a wait with its note.
	g.now = t2.Add(time.Minute)
	note := "Main is in conflict with epic-4a44bd in cli: a.go."
	if r, err = g.e.Finished("r-4a44bd", wire.ConductFinish{Note: note}, bot); err != nil || r.State != wire.ConductWaiting || r.Reason != note ||
		r.Log[len(r.Log)-1].Text != "The run waits: "+note || r.Log[len(r.Log)-1].Actor != "claude/s1" {
		t.Fatalf("%s %s %v", r.State, r.Reason, err)
	}
	// A body that says nothing is refused.
	if r, err = g.e.Finished("r-4a44bd", wire.ConductFinish{}, you); r.ID != "" || !server.Invalid.Of(err) || err.Error() != "Give begin, a gate, stopped, main or a note." {
		t.Fatalf("%v %v", r.ID, err)
	}
	if _, err = g.e.Finished("r-nope", wire.ConductFinish{Begin: true}, you); !server.NotFound.Of(err) {
		t.Fatalf("%v", err)
	}
}

func TestFinishedRefusesOpenTickets(t *testing.T) {
	g := newRig(t)
	started(t, g, openTickets(2)...)
	// Each body refuses while a ticket is open: the run cannot finish or wait.
	for _, f := range []wire.ConductFinish{{Begin: true}, {Main: map[string]string{"oversire": "3f9b2c81da"}}, {Stopped: true}, {Note: "a conflict"},
		{Gate: &wire.ConductGate{Gate: 3, State: "failed"}}} {
		if r, err := g.e.Finished("r-4a44bd", f, you); r.ID != "" || !server.Conflict.Of(err) || err.Error() != "The ticket OVERSIRE-1070 is open. Merge or skip each ticket first." || len(g.frames) != 1 {
			t.Errorf("%+v %v", f, err)
		}
	}
	// A merged ticket and a skipped ticket let the run finish.
	g.e.mu.Lock()
	g.e.runs["r-4a44bd"].Tickets[0].State, g.e.runs["r-4a44bd"].Tickets[1].State = wire.WorkerMerged, wire.WorkerSkipped
	g.e.mu.Unlock()
	if r, err := g.e.Finished("r-4a44bd", wire.ConductFinish{Begin: true}, you); err != nil || r.State != wire.ConductFinishing {
		t.Fatalf("%s %v", r.State, err)
	}
	// A run that ended refuses.
	if _, err := g.e.Stop("r-4a44bd", you); err != nil {
		t.Fatal(err)
	}
	if _, err := g.e.Finished("r-4a44bd", wire.ConductFinish{Begin: true}, you); !server.Conflict.Of(err) || err.Error() != "The run is stopped." {
		t.Fatalf("%v", err)
	}
}

func TestFinishedStopWaitsForTheUser(t *testing.T) {
	g := newRig(t)
	started(t, g, openTickets(1)...)
	reported(g, "r-4a44bd", "OVERSIRE-1070")
	if _, err := g.e.Merged("r-4a44bd", "OVERSIRE-1070", wire.ConductMerge{State: "merged"}, you); err != nil {
		t.Fatal(err)
	}
	if _, err := g.e.Finished("r-4a44bd", wire.ConductFinish{Begin: true}, you); err != nil {
		t.Fatal(err)
	}
	// The setting stop: gate 3 passed, and the run waits for the user. The run is open and nothing merged.
	g.now = t2
	passed := &wire.ConductGate{Gate: 3, State: "passed"}
	r, err := g.e.Finished("r-4a44bd", wire.ConductFinish{Gate: passed, Main: map[string]string{}, Stopped: true}, bot)
	if err != nil || r.State != wire.ConductWaiting || r.Reason != "Gate 3 passed. Merge to main with conduct finish --merge." || r.Ended != nil ||
		r.Finish == nil || !r.Finish.Stopped || !reflect.DeepEqual(r.Finish.Gate, passed) || len(r.Finish.Main) != 0 {
		t.Fatalf("%s %s %+v %v", r.State, r.Reason, r.Finish, err)
	}
	if l := r.Log[len(r.Log)-1]; l.Kind != wire.KindConductFinished || l.Text != "Gate 3 passed. The run waits for the merge to main." || l.Actor != "claude/s1" {
		t.Fatalf("%+v", l)
	}
	// A restart keeps the wait. The user merges: the run goes back to finishing, then to done. The begin keeps
	// the old finish, with the gate that the merge uses again.
	g.open()
	g.now = t2.Add(time.Minute)
	if r, err = g.e.Finished("r-4a44bd", wire.ConductFinish{Begin: true}, you); err != nil || r.State != wire.ConductFinishing || !r.Finish.Stopped {
		t.Fatalf("%s %v", r.State, err)
	}
	g.now = t2.Add(2 * time.Minute)
	if r, err = g.e.Finished("r-4a44bd", wire.ConductFinish{Gate: passed, Main: map[string]string{"oversire": "3f9b2c81da", "cli": "8e1d40c7ab"}}, you); err != nil ||
		r.State != wire.ConductDone || r.Ended == nil || !r.Ended.Equal(t2.Add(2*time.Minute)) || r.Reason != "" || r.Finish.Stopped || r.Finish.Main["cli"] != "8e1d40c7ab" {
		t.Fatalf("%+v %v", r.Finish, err)
	}
	if ids(g.e.List(true, "")) != "" {
		t.Fatal("a done run is open")
	}
}

func TestFinishedMainEndsTheRun(t *testing.T) {
	g := newRig(t)
	started(t, g, openTickets(1)...)
	reported(g, "r-4a44bd", "OVERSIRE-1070")
	if _, err := g.e.Merged("r-4a44bd", "OVERSIRE-1070", wire.ConductMerge{State: "merged"}, you); err != nil {
		t.Fatal(err)
	}
	if _, err := g.e.Finished("r-4a44bd", wire.ConductFinish{Begin: true}, you); err != nil {
		t.Fatal(err)
	}
	// The merge to main ends the run: done, with the end time and the line conduct.finished.
	g.now = t2
	r, err := g.e.Finished("r-4a44bd", wire.ConductFinish{Gate: &wire.ConductGate{Gate: 3, State: "passed"}, Main: map[string]string{"oversire": "3f9b2c81da", "cli": "8e1d40c7ab"}}, bot)
	if err != nil || r.State != wire.ConductDone || r.Ended == nil || !r.Ended.Equal(t2) || r.Reason != "" || r.Finish == nil || len(r.Finish.Main) != 2 ||
		!r.Finish.At.Equal(t2) {
		t.Fatalf("%+v %v", r, err)
	}
	if l := r.Log[len(r.Log)-1]; l.Kind != wire.KindConductFinished || l.Text != "Run done: epic-4a44bd merged to main in cli, oversire (local, not pushed)." || l.ActorType != wire.ActorAgent {
		t.Fatalf("%+v", l)
	}
	// The end is on disk: a restart keeps it.
	g.open()
	if got := g.get(t, "r-4a44bd"); got.State != wire.ConductDone || got.Ended == nil {
		t.Fatalf("%+v", got)
	}
}

// A run takes at most ten other machines, and each is another machine than its own (OVERSIRE-1158).
func TestStartRefusesTooManyWorkerMachines(t *testing.T) {
	g := newRig(t)
	s := startOf(openTickets(1)...)
	s.WorkerMachines = make([]string, maxWorkerMachines+1)
	for i := range s.WorkerMachines {
		s.WorkerMachines[i] = fmt.Sprintf("mac-%d", i)
	}
	if r, err := g.e.Start(s, you); r.ID != "" || !server.Invalid.Of(err) || err.Error() != "The run takes at most 10 worker machines." {
		t.Fatalf("%+v %v", r.ID, err)
	}
	s.WorkerMachines = []string{"mini", "mbp"}
	if r, err := g.e.Start(s, you); r.ID != "" || !server.Invalid.Of(err) || err.Error() != "Give only other machines: mbp is the machine of the run." {
		t.Fatalf("%+v %v", r.ID, err)
	}
	s.WorkerMachines = []string{"mini", "mba"}
	if r, err := g.e.Start(s, you); err != nil || !reflect.DeepEqual(r.WorkerMachines, []string{"mini", "mba"}) {
		t.Fatalf("%+v %v", r.WorkerMachines, err)
	}
	// A run with no other machine sends no workerMachines: the field is optional in the contract.
	if r := started(t, newRig(t), openTickets(1)...); r.WorkerMachines != nil {
		t.Fatalf("%+v", r.WorkerMachines)
	}
}

// A worker moves to another machine only when the run grants that machine (OVERSIRE-1158).
func TestPatchWorkerRefusesAMachineThatIsNotGranted(t *testing.T) {
	g := newRig(t)
	s := startOf(openTickets(2)...)
	s.WorkerMachines = []string{"mini"}
	if _, err := g.e.Start(s, you); err != nil {
		t.Fatal(err)
	}
	if _, err := g.e.Next(context.Background(), "r-4a44bd", wire.ConductNextRequest{}, you); err != nil {
		t.Fatal(err)
	}
	p := wire.ConductWorkerPatch{State: wire.WorkerWorking, Machine: "mba", Root: "/Users/fritz/Projects/oversire-workspace"}
	if r, err := g.e.PatchWorker("r-4a44bd", "OVERSIRE-1070", p, bot); r.ID != "" || !server.Conflict.Of(err) || err.Error() != "The run r-4a44bd does not let workers run on mba." {
		t.Fatalf("%+v %v", r.ID, err)
	}
	// A granted machine and its root go on the ticket with the bind.
	p.Machine = "mini"
	r, err := g.e.PatchWorker("r-4a44bd", "OVERSIRE-1070", p, bot)
	if w := r.Tickets[0]; err != nil || w.State != wire.WorkerWorking || w.Machine != "mini" || w.Root != p.Root {
		t.Fatalf("%+v %v", w, err)
	}
	// A release after a failed start clears them with the rest of the claim.
	if r, err = g.e.PatchWorker("r-4a44bd", "OVERSIRE-1071", wire.ConductWorkerPatch{Machine: "mini", Root: "/m"}, you); err != nil || r.Tickets[1].Machine != "mini" {
		t.Fatalf("%+v %v", r.Tickets[1], err)
	}
	if r, err = g.e.PatchWorker("r-4a44bd", "OVERSIRE-1071", wire.ConductWorkerPatch{State: wire.WorkerOpen, Note: "mini is offline"}, you); err != nil {
		t.Fatal(err)
	}
	if w := r.Tickets[1]; w.State != wire.WorkerOpen || w.Machine != "" || w.Root != "" || w.Note != "mini is offline" {
		t.Fatalf("%+v", w)
	}
}

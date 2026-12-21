package conduct

import (
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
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

// run makes a running run of the epic 4a44bd with one worker.
func run(id string, state wire.ConductState, started time.Time) wire.ConductRun {
	return wire.ConductRun{ID: id, Scope: wire.ConductScope{Kind: wire.ConductEpic, Project: "OVERSIRE", ShortID: "4a44bd", Item: "EPIC-7C21B1F0C2D4", Title: "Critical path"},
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
	g.e = NewEngine(NewStore(g.dir), func(r wire.ConductRun) { g.frames = append(g.frames, r) }, func() time.Time { return g.now })
	g.e.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	return g.e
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

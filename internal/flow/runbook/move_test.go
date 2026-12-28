package runbook

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/session"
)

// TestMoveState copies a run in each state from the old files. Each run goes on, and no step starts two times.
func TestMoveState(t *testing.T) {
	ctx, g, data := context.Background(), newRig(t), t.TempDir()
	write := func(name, body string) {
		t.Helper()
		file := filepath.Join(data, "runbooks", name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte(body), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	// old writes a run as the old store did.
	old := func(r RunbookRun) {
		t.Helper()
		raw, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		write(r.ID+".json", string(raw))
	}
	// move is a start of the daemon: the copy, then an engine.
	move := func() {
		t.Helper()
		if err := MoveState(ctx, data, g.db); err != nil {
			t.Fatal(err)
		}
		g.reopen()
	}

	gated := linear()
	gated.Steps[1].PauseBefore = true
	gate := g.start(t, gated)
	gate = g.done(t, gate.ID, "plan", VerdictDone, "") // plan.1 pane-1, then it waits at build
	working := g.startFor(t, linear(), "OVERSIRE-2")   // pane-2
	ended := g.startFor(t, linear(), "OVERSIRE-3")     // pane-3
	stopped := g.startFor(t, linear(), "OVERSIRE-4")   // pane-4
	act(t, g.e.Stop, stopped.ID)
	stopped = g.run(t, stopped.ID)
	finished := g.startFor(t, linear(), "OVERSIRE-5") // pane-5, pane-6
	g.done(t, finished.ID, "plan", VerdictDone, "")
	finished = g.done(t, finished.ID, "build", VerdictDone, "")
	// The daemon stopped during a launch: the session is there, but the run does not name it.
	starting := g.startFor(t, linear(), "OVERSIRE-6") // pane-7
	starting.Steps[0] = StepRun{Step: "plan", Round: 1, State: StepStarting, Started: starting.Steps[0].Started}
	launches := g.l.Count()

	// The same book and launcher, on a database with no run.
	g.db = fleettest.DB(t, t.TempDir())
	move()
	if runs := g.e.List(""); len(runs) != 0 {
		t.Fatalf("no file: %v", runs)
	}
	for _, r := range []RunbookRun{gate, working, ended, stopped, finished, starting} {
		old(r)
	}
	write("rb_bad.json", `{"id":`)
	write("rb_noid.json", `{}`)
	write("notes.txt", "no run")
	// A file that does not read must not stop the start.
	if err := os.Symlink(t.TempDir(), filepath.Join(data, "runbooks", "rb_link.json")); err != nil {
		t.Log("no symlink:", err)
	}
	g.b.Set(session.DaemonSession{ID: "pane-2", Runtime: "orca", State: session.PhaseWorking})
	g.b.Set(session.DaemonSession{ID: "p9", Runtime: "orca", Key: stepKey(starting.ID, "plan", 1), State: session.PhaseWorking})
	g.b.Set(session.DaemonSession{ID: "pane-3", Runtime: "orca", State: session.PhaseFailed})
	move()
	if n := len(g.e.List("")); n != 6 {
		t.Fatalf("%d runs", n)
	}
	g.c.Add(StartWait)
	g.e.check(ctx)
	expect(t, g.run(t, gate.ID), RunGate, "build", "plan.1:done build.1:waits")
	expect(t, g.run(t, working.ID), RunRunning, "plan", "plan.1:working")
	expect(t, g.run(t, ended.ID), RunPaused, "plan", "plan.1:ended")
	expect(t, g.run(t, stopped.ID), RunStopped, "plan", "plan.1:ended")
	expect(t, g.run(t, finished.ID), RunDone, "", "plan.1:done build.1:done")
	expect(t, g.run(t, starting.ID), RunRunning, "plan", "plan.1:working")
	if n := g.l.Count(); n != launches {
		t.Fatalf("the start launched %d steps", n-launches)
	}

	// Each open run goes on with one launch.
	expect(t, g.done(t, working.ID, "plan", VerdictDone, ""), RunRunning, "build", "plan.1:done build.1:working")
	act(t, g.e.Approve, gate.ID)
	expect(t, g.run(t, gate.ID), RunRunning, "build", "plan.1:done build.1:working")
	expect(t, g.done(t, starting.ID, "plan", VerdictDone, ""), RunRunning, "build", "plan.1:done build.1:working")
	act(t, g.e.Resume, ended.ID)
	expect(t, g.run(t, ended.ID), RunRunning, "plan", "plan.1:ended plan.2:working")
	if n := g.l.Count(); n != launches+4 {
		t.Fatalf("%d new launches", n-launches)
	}

	// A second start copies nothing: a change of an old file has no effect.
	old(gate)
	old(working)
	move()
	expect(t, g.run(t, gate.ID), RunRunning, "build", "plan.1:done build.1:working")
	expect(t, g.run(t, working.ID), RunRunning, "build", "plan.1:done build.1:working")
}

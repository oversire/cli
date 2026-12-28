package conduct_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/flow/conduct"
)

func TestConductFixtures(t *testing.T) {
	contracttest.RoundTrip[conduct.ConductRun](t, "conduct-run")
	contracttest.RoundTrip[conduct.ConductStart](t, "conduct-start")
	contracttest.RoundTrip[conduct.ConductNext](t, "conduct-next")
	contracttest.RoundTrip[conduct.ConductReport](t, "conduct-report")
	contracttest.RoundTrip[conduct.ConductMerge](t, "conduct-merge")
	contracttest.RoundTrip[conduct.ConductFinish](t, "conduct-finish")
	contracttest.RoundTrip[conduct.ConductWorkerPatch](t, "conduct-worker-patch")
	contracttest.RoundTrip[conduct.ConductPreview](t, "conduct-preview")
	contracttest.RoundTrip[conduct.ConductLaunched](t, "conduct-launched")
}

func TestConductStateOpenAndSlot(t *testing.T) {
	for s, want := range map[conduct.ConductState]bool{
		conduct.ConductRunning: true, conduct.ConductPaused: true, conduct.ConductFinishing: true, conduct.ConductWaiting: true, conduct.ConductDone: false, conduct.ConductStopped: false,
	} {
		if s.Open() != want {
			t.Errorf("%s open: %v", s, s.Open())
		}
	}
	for s, want := range map[conduct.ConductWorkerState]bool{
		conduct.WorkerOpen: false, conduct.WorkerStarting: true, conduct.WorkerWorking: true, conduct.WorkerParked: true,
		conduct.WorkerReported: false, conduct.WorkerBlocked: false, conduct.WorkerMerged: false, conduct.WorkerSkipped: false,
	} {
		if s.Slot() != want {
			t.Errorf("%s slot: %v", s, s.Slot())
		}
	}
	// A state that this daemon does not know stays as it is.
	var r conduct.ConductRun
	if err := app.Decode([]byte(`{"id":"r-x","state":"later"}`), &r); err != nil {
		t.Fatal(err)
	}
	if r.State != "later" || r.State.Open() {
		t.Fatalf("%q is open: %v", r.State, r.State.Open())
	}
}

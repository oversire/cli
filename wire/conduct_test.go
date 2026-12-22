package wire

import "testing"

func TestConductFixtures(t *testing.T) {
	roundTrip[ConductRun](t, "conduct-run")
	roundTrip[ConductStart](t, "conduct-start")
	roundTrip[ConductNext](t, "conduct-next")
	roundTrip[ConductReport](t, "conduct-report")
	roundTrip[ConductMerge](t, "conduct-merge")
	roundTrip[ConductFinish](t, "conduct-finish")
	roundTrip[ConductWorkerPatch](t, "conduct-worker-patch")
	roundTrip[ConductPreview](t, "conduct-preview")
	roundTrip[ConductLaunched](t, "conduct-launched")
}

func TestConductStateOpenAndSlot(t *testing.T) {
	for s, want := range map[ConductState]bool{
		ConductRunning: true, ConductPaused: true, ConductFinishing: true, ConductWaiting: true, ConductDone: false, ConductStopped: false,
	} {
		if s.Open() != want {
			t.Errorf("%s open: %v", s, s.Open())
		}
	}
	for s, want := range map[ConductWorkerState]bool{
		WorkerOpen: false, WorkerStarting: true, WorkerWorking: true, WorkerParked: true,
		WorkerReported: false, WorkerBlocked: false, WorkerMerged: false, WorkerSkipped: false,
	} {
		if s.Slot() != want {
			t.Errorf("%s slot: %v", s, s.Slot())
		}
	}
	// A state that this daemon does not know stays as it is.
	var r ConductRun
	if err := Decode([]byte(`{"id":"r-x","state":"later"}`), &r); err != nil {
		t.Fatal(err)
	}
	if r.State != "later" || r.State.Open() {
		t.Fatalf("%q is open: %v", r.State, r.State.Open())
	}
}

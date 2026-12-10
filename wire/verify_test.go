package wire

import (
	"reflect"
	"testing"
)

func TestVerifyFixtures(t *testing.T) {
	roundTrip[VerifyRun](t, "verify-run")
	roundTrip[VerifyRequest](t, "verify-request")
	roundTrip[VerifyRunAnswer](t, "verify-run-answer")
	roundTrip[VerifyRunsPage](t, "verify-runs-page")
	roundTrip[VerifyLog](t, "verify-log")
	roundTrip[VerifyLoad](t, "verify-load")
	roundTrip[VerifyMachineSettings](t, "verify-machine-settings")
	roundTrip[VerifyPlacement](t, "verify-placement")
	roundTrip[VerifyPlacementFrame](t, "verify-placement-frame")
	roundTrip[VerifyClaim](t, "verify-claim")
	roundTrip[VerifyClaimAnswer](t, "verify-claim-answer")
	roundTrip[VerifyRemote](t, "verify-remote")
	roundTrip[VerifyRepoSettings](t, "verify-repo-settings")
	roundTrip[VerifyStatus](t, "verify-status")
	roundTrip[VerifyStatusesPage](t, "verify-statuses-page")
	roundTrip[VerifyPushCheckAnswer](t, "verify-push-check-answer")
	roundTrip[VerifyFrame](t, "verify-frame")
	roundTrip[TestMap](t, "test-map")
	roundTrip[TestMapRevision](t, "test-map-revision")
	roundTrip[TestGraph](t, "test-graph")
	roundTrip[TestMapView](t, "test-map-view")
	roundTrip[TestMapsPage](t, "test-maps-page")
	roundTrip[TestMapHistory](t, "test-map-history")
	roundTrip[TestMapOutline](t, "test-map-outline")
	roundTrip[TestMapPut](t, "test-map-put")
	roundTrip[TestMapRestore](t, "test-map-restore")
	roundTrip[TestMapDecide](t, "test-map-decide")
	roundTrip[TestMapExplain](t, "test-map-explain")
	roundTrip[TestMapFrame](t, "test-map-frame")
	roundTrip[TestMapExport](t, "test-map-export")
	roundTrip[UnitPass](t, "unit-pass")
	roundTrip[UnitPassQuery](t, "unit-pass-query")
	roundTrip[UnitPassesPage](t, "unit-passes-page")
	roundTrip[VerifySelection](t, "verify-selection")
	roundTrip[VerifyFinding](t, "verify-finding")
	roundTrip[VerifyFindingPatch](t, "verify-finding-patch")
	roundTrip[VerifyFindingsPage](t, "verify-findings-page")
	roundTrip[VerifyFindingFrame](t, "verify-finding-frame")
	roundTrip[VerifyFindingsAI](t, "verify-findings-ai")
	roundTrip[VerifyNote](t, "verify-note")
	roundTrip[CIStats](t, "ci-stats")
	roundTrip[VerifyStats](t, "verify-stats")
}

func TestVerifyRunStateDone(t *testing.T) {
	for s, want := range map[VerifyRunState]bool{
		VerifyQueued: false, VerifyRunning: false, VerifyPassed: true, VerifyFailed: true,
		VerifyCancelled: true, VerifyTimedOut: true, VerifyError: true,
	} {
		if s.Done() != want {
			t.Errorf("%s: Done is %v", s, !want)
		}
	}
}

func TestVerifyRunSummaryDropsTheCommand(t *testing.T) {
	var r VerifyRun
	if err := Decode(fixtures(t, "verify-run")["passed.json"], &r); err != nil {
		t.Fatal(err)
	}
	if r.Command == "" {
		t.Fatal("the fixture has no command")
	}
	s := r.Summary()
	if s.Command != "" {
		t.Fatal("Summary keeps the command")
	}
	if r.Command == "" {
		t.Fatal("Summary changed the original")
	}
	r.Command, s.Command = "", ""
	if !reflect.DeepEqual(r, s) {
		t.Fatal("Summary changed another field")
	}
}

func TestHookSettingsWithoutVerifyRedirect(t *testing.T) {
	files := fixtures(t, "hook-settings")
	var old, set HookSettings
	if err := Decode(files["on.json"], &old); err != nil {
		t.Fatal(err)
	}
	if old.VerifyRedirect != nil {
		t.Fatal("on.json has no verifyRedirect")
	}
	if err := Decode(files["verify.json"], &set); err != nil || set.VerifyRedirect == nil || *set.VerifyRedirect {
		t.Fatalf("verify.json: %v %+v", err, set)
	}
}

func TestVerifyHandedBackFixtureHasTheFault(t *testing.T) {
	var r VerifyRun
	if err := Decode(fixtures(t, "verify-run")["handed-back.json"], &r); err != nil {
		t.Fatal(err)
	}
	if r.State != VerifyQueued || r.EnvFault != EnvFaultDeps || r.Reason == "" {
		t.Fatalf("%+v", r)
	}
}

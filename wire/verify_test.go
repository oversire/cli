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
	roundTrip[VerifyFinding](t, "verify-finding")
	roundTrip[VerifyFindingPatch](t, "verify-finding-patch")
	roundTrip[VerifyFindingsPage](t, "verify-findings-page")
	roundTrip[VerifyFindingFrame](t, "verify-finding-frame")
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

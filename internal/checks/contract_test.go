package checks_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
)

// sameRef decodes a ref of a subject strictly and checks that the subject of the decoded ref has the same JSON.
func sameRef[T any](t *testing.T, name string, s event.SubjectRef, subject func(T) event.SubjectRef) {
	t.Helper()
	var ref T
	if err := app.Decode(s.Ref, &ref); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	contracttest.SameJSON(t, name, s.Ref, subject(ref).Ref)
	if got := subject(ref).Kind; got != s.Kind {
		t.Errorf("%s: kind %q", name, got)
	}
}

func TestCIFixtures(t *testing.T) {
	contracttest.RoundTrip[checks.CIRunsDoc](t, "ci-runs-doc")
	contracttest.RoundTrip[checks.CIJobsDoc](t, "ci-jobs-doc")
	contracttest.RoundTrip[checks.CIChecksDoc](t, "ci-checks-doc")
	contracttest.RoundTrip[checks.CIStateDoc](t, "ci-state-doc")
	contracttest.RoundTrip[checks.CIRollup](t, "ci-rollup")
	contracttest.RoundTrip[checks.CIRunsPage](t, "ci-runs-page")
	contracttest.RoundTrip[checks.CIRunAnswer](t, "ci-run-answer")
	contracttest.RoundTrip[checks.CIFailuresAnswer](t, "ci-failures-answer")
	contracttest.RoundTrip[checks.CILogView](t, "ci-log-view")
	contracttest.RoundTrip[checks.CIWorkflows](t, "ci-workflows")
	contracttest.RoundTrip[checks.CIActionRequest](t, "ci-action-request")
	contracttest.RoundTrip[checks.CIActionResult](t, "ci-action-result")
	contracttest.RoundTrip[checks.CIWatch](t, "ci-watch")
	contracttest.RoundTrip[checks.CIExplainRequest](t, "ci-explain-request")
	contracttest.RoundTrip[checks.CIExplanation](t, "ci-explanation")
	contracttest.RoundTrip[checks.CIWatchRequest](t, "ci-watch-request")
	contracttest.RoundTrip[checks.CIWatchAnswer](t, "ci-watch-answer")
	contracttest.RoundTrip[checks.CIHistoryDoc](t, "ci-history-doc")
}

func TestCIWatchRequestUntil(t *testing.T) {
	var r checks.CIWatchRequest
	if err := app.Decode(contracttest.Fixtures(t, "ci-watch-request")["notify-until.json"], &r); err != nil || r.Until != checks.CIUntilRun {
		t.Fatalf("%v %q", err, r.Until)
	}
}

func TestParseCIWaitUntil(t *testing.T) {
	for in, want := range map[string]checks.CIWaitUntil{"": checks.CIUntilJob, "job": checks.CIUntilJob, "run": checks.CIUntilRun, "all": checks.CIUntilAll} {
		if got, err := checks.ParseCIWaitUntil(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"fail-fast", "JOB"} {
		if _, err := checks.ParseCIWaitUntil(in); !errors.Is(err, checks.ErrBadCIUntil) {
			t.Errorf("%q: %v", in, err)
		}
	}
}

func TestCIRunViewFailedJobs(t *testing.T) {
	var jobs []checks.CIJob
	for i, c := range []string{"failure", "timed_out", "startup_failure", "cancelled", "success", ""} {
		jobs = append(jobs, checks.CIJob{ID: strconv.Itoa(i), Conclusion: c})
	}
	var ids []string
	for _, j := range (checks.CIRunView{Jobs: jobs}).FailedJobs() {
		ids = append(ids, j.ID)
	}
	if !slices.Equal(ids, []string{"0", "1", "2"}) {
		t.Fatalf("%v", ids)
	}
}

func TestCIRepoStateHas(t *testing.T) {
	s := checks.CIRepoState{Capabilities: []string{"logs", "rerun"}}
	if !s.Has("logs") || s.Has("cancel") {
		t.Error("Has")
	}
}

func TestDaemonFixtures(t *testing.T) {
	contracttest.RoundTrip[checks.IgnoredFailure](t, "ignored-failure")
}

func TestVerifyFixtures(t *testing.T) {
	contracttest.RoundTrip[checks.VerifyRun](t, "verify-run")
	contracttest.RoundTrip[checks.VerifyRequest](t, "verify-request")
	contracttest.RoundTrip[checks.VerifyRunAnswer](t, "verify-run-answer")
	contracttest.RoundTrip[checks.VerifyRunsPage](t, "verify-runs-page")
	contracttest.RoundTrip[checks.VerifyLog](t, "verify-log")
	contracttest.RoundTrip[checks.VerifyMachines](t, "verify-machines")
	contracttest.RoundTrip[checks.VerifyAgain](t, "verify-again")
	contracttest.RoundTrip[checks.VerifyLoad](t, "verify-load")
	contracttest.RoundTrip[checks.VerifyMachineSettings](t, "verify-machine-settings")
	contracttest.RoundTrip[checks.VerifyPlacement](t, "verify-placement")
	contracttest.RoundTrip[checks.VerifyClaim](t, "verify-claim")
	contracttest.RoundTrip[checks.VerifyClaimAnswer](t, "verify-claim-answer")
	contracttest.RoundTrip[checks.VerifyRemote](t, "verify-remote")
	contracttest.RoundTrip[checks.VerifyRepoSettings](t, "verify-repo-settings")
	contracttest.RoundTrip[checks.VerifyStatus](t, "verify-status")
	contracttest.RoundTrip[checks.VerifyStatusesPage](t, "verify-statuses-page")
	contracttest.RoundTrip[checks.VerifyPushCheckAnswer](t, "verify-push-check-answer")
	contracttest.RoundTrip[checks.TestMap](t, "test-map")
	contracttest.RoundTrip[checks.TestMapRevision](t, "test-map-revision")
	contracttest.RoundTrip[checks.TestGraph](t, "test-graph")
	contracttest.RoundTrip[checks.TestMapView](t, "test-map-view")
	contracttest.RoundTrip[checks.TestMapsPage](t, "test-maps-page")
	contracttest.RoundTrip[checks.TestMapHistory](t, "test-map-history")
	contracttest.RoundTrip[checks.TestMapOutline](t, "test-map-outline")
	contracttest.RoundTrip[checks.TestMapPut](t, "test-map-put")
	contracttest.RoundTrip[checks.TestMapRestore](t, "test-map-restore")
	contracttest.RoundTrip[checks.TestMapDecide](t, "test-map-decide")
	contracttest.RoundTrip[checks.TestMapExplain](t, "test-map-explain")
	contracttest.RoundTrip[checks.TestMapExport](t, "test-map-export")
	contracttest.RoundTrip[checks.UnitPass](t, "unit-pass")
	contracttest.RoundTrip[checks.UnitPassQuery](t, "unit-pass-query")
	contracttest.RoundTrip[checks.UnitPassesPage](t, "unit-passes-page")
	contracttest.RoundTrip[checks.VerifySelection](t, "verify-selection")
	contracttest.RoundTrip[checks.VerifyFinding](t, "verify-finding")
	contracttest.RoundTrip[checks.VerifyFindingPatch](t, "verify-finding-patch")
	contracttest.RoundTrip[checks.VerifyFindingsPage](t, "verify-findings-page")
	contracttest.RoundTrip[checks.VerifyFindingsAI](t, "verify-findings-ai")
	contracttest.RoundTrip[checks.VerifyNote](t, "verify-note")
	contracttest.RoundTrip[checks.CIStats](t, "ci-stats")
	contracttest.RoundTrip[checks.VerifyStats](t, "verify-stats")
}

func TestVerifyRunStateDone(t *testing.T) {
	for s, want := range map[checks.VerifyRunState]bool{
		checks.VerifyQueued: false, checks.VerifyRunning: false, checks.VerifyPassed: true, checks.VerifyFailed: true,
		checks.VerifyCancelled: true, checks.VerifyTimedOut: true, checks.VerifyError: true,
	} {
		if s.Done() != want {
			t.Errorf("%s: Done is %v", s, !want)
		}
	}
}

func TestVerifyRunSummaryDropsTheCommand(t *testing.T) {
	var r checks.VerifyRun
	if err := app.Decode(contracttest.Fixtures(t, "verify-run")["passed.json"], &r); err != nil {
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

func TestVerifyHandedBackFixtureHasTheFault(t *testing.T) {
	var r checks.VerifyRun
	if err := app.Decode(contracttest.Fixtures(t, "verify-run")["handed-back.json"], &r); err != nil {
		t.Fatal(err)
	}
	if r.State != checks.VerifyQueued || r.EnvFault != checks.EnvFaultDeps || r.Reason == "" {
		t.Fatalf("%+v", r)
	}
}

func TestParseVerifyPin(t *testing.T) {
	for in, want := range map[string]checks.VerifyToolchain{
		"golangci-lint@2.14.0":     {Name: "golangci-lint", Version: "2.14.0", Source: checks.PinSourceSettings},
		"npm:@biomejs/biome@1.9.4": {Name: "npm:@biomejs/biome", Version: "1.9.4", Source: checks.PinSourceSettings},
	} {
		got, err := checks.ParseVerifyPin(in)
		if err != nil || got != want {
			t.Errorf("%s: %+v %v", in, got, err)
		}
	}
	for in, text := range map[string]string{
		"node@22":              "needs an exact version",
		"node@lts":             "needs an exact version",
		"node@22.19.0-rc1":     "needs an exact version",
		"node":                 "Give the pin as TOOL@VERSION",
		"@1.2.3":               "Give the pin as TOOL@VERSION",
		"node@":                "Give the pin as TOOL@VERSION",
		"no de@1.2.3":          "Give the pin as TOOL@VERSION",
		"daemon@1.0.0":         "Verify cannot pin daemon.",
		"packageManager@9.0.0": "Verify cannot pin packageManager.",
		"xcodebuild@26.0.1":    "Verify cannot pin xcodebuild.",
	} {
		if _, err := checks.ParseVerifyPin(in); err == nil || !strings.Contains(err.Error(), text) {
			t.Errorf("%s: %v", in, err)
		}
	}
}

func TestVerifyRunStalled(t *testing.T) {
	s := &checks.VerifyStall{Since: time.Date(2026, 12, 3, 10, 5, 1, 0, time.UTC), Hint: "No output and no CPU for 5 min."}
	for _, c := range []struct {
		state checks.VerifyRunState
		stall *checks.VerifyStall
		want  bool
	}{
		{checks.VerifyRunning, s, true},
		{checks.VerifyRunning, nil, false},
		{checks.VerifyPassed, s, false},
		{checks.VerifyQueued, s, false},
	} {
		if got := (checks.VerifyRun{State: c.state, Stall: c.stall}).Stalled(); got != c.want {
			t.Errorf("%s with stall %v: %v", c.state, c.stall != nil, got)
		}
	}
}

func TestVerifyStallEqual(t *testing.T) {
	at := time.Date(2026, 12, 3, 10, 5, 1, 0, time.UTC)
	a := &checks.VerifyStall{Since: at, Hint: "h"}
	var none *checks.VerifyStall
	if !none.Equal(nil) || none.Equal(a) || a.Equal(nil) {
		t.Fatal("nil")
	}
	if !a.Equal(&checks.VerifyStall{Since: at.In(time.FixedZone("x", 3600)), Hint: "h"}) {
		t.Fatal("same time in another zone")
	}
	if a.Equal(&checks.VerifyStall{Since: at.Add(time.Second), Hint: "h"}) || a.Equal(&checks.VerifyStall{Since: at, Hint: "h", ScreenLocked: true}) {
		t.Fatal("different marks are equal")
	}
}

func TestActionFixtures(t *testing.T) {
	contracttest.RoundTrip[checks.RunAction](t, "run-action")

	var job struct {
		Kind string        `json:"kind"`
		Ref  checks.JobRef `json:"ref"`
	}
	data := contracttest.Fixtures(t, "subject-ref")["job.json"]
	if err := app.Decode(data, &job); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(job)
	contracttest.SameJSON(t, "subject-ref/job.json", data, out)

	// subject-ref has no item, change or run. The events have them.
	seen := map[string]bool{}
	for name, data := range contracttest.Fixtures(t, "provider-event") {
		var e vendors.ProviderEvent
		if err := app.Decode(data, &e); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		switch e.Subject.Kind {
		case "item":
			sameRef(t, name, e.Subject, session.ItemSubject)
		case "change":
			sameRef(t, name, e.Subject, code.ChangeSubject)
		case "run":
			sameRef(t, name, e.Subject, checks.RunSubject)
		}
		seen[e.Subject.Kind] = true
	}
	if !seen["item"] || !seen["change"] || !seen["run"] {
		t.Errorf("subjects of the events: %v", seen)
	}
}

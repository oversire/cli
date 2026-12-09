package wire

import (
	"errors"
	"slices"
	"strconv"
	"testing"
)

func TestCIFixtures(t *testing.T) {
	roundTrip[CIRunsDoc](t, "ci-runs-doc")
	roundTrip[CIJobsDoc](t, "ci-jobs-doc")
	roundTrip[CIChecksDoc](t, "ci-checks-doc")
	roundTrip[CIStateDoc](t, "ci-state-doc")
	roundTrip[CIRollup](t, "ci-rollup")
	roundTrip[CIRunsPage](t, "ci-runs-page")
	roundTrip[CIRunAnswer](t, "ci-run-answer")
	roundTrip[CIFailuresAnswer](t, "ci-failures-answer")
	roundTrip[CILogView](t, "ci-log-view")
	roundTrip[CIWorkflows](t, "ci-workflows")
	roundTrip[CIActionRequest](t, "ci-action-request")
	roundTrip[CIActionResult](t, "ci-action-result")
	roundTrip[CIWatch](t, "ci-watch")
	roundTrip[CIExplainRequest](t, "ci-explain-request")
	roundTrip[CIExplanation](t, "ci-explanation")
	roundTrip[CIWatchRequest](t, "ci-watch-request")
	roundTrip[CIWatchAnswer](t, "ci-watch-answer")
	roundTrip[CIFrame](t, "ci-frame")
	roundTrip[CIHistoryDoc](t, "ci-history-doc")
}

func TestCIWatchRequestUntil(t *testing.T) {
	var r CIWatchRequest
	if err := Decode(fixtures(t, "ci-watch-request")["notify-until.json"], &r); err != nil || r.Until != CIUntilRun {
		t.Fatalf("%v %q", err, r.Until)
	}
}

func TestParseCIWaitUntil(t *testing.T) {
	for in, want := range map[string]CIWaitUntil{"": CIUntilJob, "job": CIUntilJob, "run": CIUntilRun, "all": CIUntilAll} {
		if got, err := ParseCIWaitUntil(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"fail-fast", "JOB"} {
		if _, err := ParseCIWaitUntil(in); !errors.Is(err, ErrBadCIUntil) {
			t.Errorf("%q: %v", in, err)
		}
	}
}

func TestCIRunViewFailedJobs(t *testing.T) {
	var jobs []CIJob
	for i, c := range []string{"failure", "timed_out", "startup_failure", "cancelled", "success", ""} {
		jobs = append(jobs, CIJob{ID: strconv.Itoa(i), Conclusion: c})
	}
	var ids []string
	for _, j := range (CIRunView{Jobs: jobs}).FailedJobs() {
		ids = append(ids, j.ID)
	}
	if !slices.Equal(ids, []string{"0", "1", "2"}) {
		t.Fatalf("%v", ids)
	}
}

func TestCIRepoStateHas(t *testing.T) {
	s := CIRepoState{Capabilities: []string{"logs", "rerun"}}
	if !s.Has("logs") || s.Has("cancel") {
		t.Error("Has")
	}
}

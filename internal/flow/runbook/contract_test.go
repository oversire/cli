package runbook_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/flow/runbook"
)

func TestDaemonFixtures(t *testing.T) {
	contracttest.RoundTrip[runbook.ProjectRunbooks](t, "project-runbooks")
}

func TestRunbookFixtures(t *testing.T) {
	contracttest.RoundTrip[runbook.RunbookStart](t, "runbook-start")
	contracttest.RoundTrip[runbook.RunbookRun](t, "runbook-run")
	contracttest.RoundTrip[runbook.StepDone](t, "step-done")
	contracttest.RoundTrip[runbook.StepPatch](t, "step-patch")
}

func TestRunbookLookup(t *testing.T) {
	var r runbook.RunbookRun
	if err := app.Decode(contracttest.Fixtures(t, "runbook-run")["paused-round-limit.json"], &r); err != nil {
		t.Fatal(err)
	}
	if !r.State.Open() || r.Runbook.Step("review-plan").Review.Fix != "plan-fixes" || r.Runbook.Index("implement") != 3 || r.Runbook.Step("x") != nil {
		t.Fatalf("%+v", r)
	}
}

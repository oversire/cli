package work_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/tracker/work"
)

func TestAIFixtures(t *testing.T) {
	contracttest.RoundTrip[work.IntakeList](t, "intake-list")
}

func TestDaemonFixtures(t *testing.T) {
	contracttest.RoundTrip[work.ReadMark](t, "read-mark")
}

func TestWebSettingsFixtures(t *testing.T) {
	contracttest.RoundTrip[work.ProjectMemory](t, "project-memory")
}

func TestWorkFixtures(t *testing.T) {
	contracttest.RoundTrip[work.NeedsList](t, "needs-list")
	contracttest.RoundTrip[work.NeedsSnooze](t, "needs-snooze")
	contracttest.RoundTrip[work.Snooze](t, "snooze")
	contracttest.RoundTrip[work.CatchUp](t, "catch-up")
	contracttest.RoundTrip[work.CatchConfirm](t, "catch-confirm")
	contracttest.RoundTrip[work.ItemList](t, "item-list")
	contracttest.RoundTrip[work.ItemView](t, "item-view")
	contracttest.RoundTrip[work.ProjectList](t, "project-list")
	contracttest.RoundTrip[work.EpicRow](t, "epic-row")
	contracttest.RoundTrip[work.EpicView](t, "epic-view")
	contracttest.RoundTrip[work.ItemDraft](t, "item-draft")
	contracttest.RoundTrip[work.CIDigest](t, "ci-digest")
	contracttest.RoundTrip[work.ProjectPlan](t, "project-plan")
}

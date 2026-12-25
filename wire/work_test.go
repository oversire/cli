package wire

import "testing"

func TestWorkFixtures(t *testing.T) {
	roundTrip[NeedsList](t, "needs-list")
	roundTrip[NeedsSnooze](t, "needs-snooze")
	roundTrip[Snooze](t, "snooze")
	roundTrip[CatchUp](t, "catch-up")
	roundTrip[CatchConfirm](t, "catch-confirm")
	roundTrip[ItemList](t, "item-list")
	roundTrip[ItemView](t, "item-view")
	roundTrip[ProjectList](t, "project-list")
	roundTrip[EpicRow](t, "epic-row")
	roundTrip[EpicView](t, "epic-view")
	roundTrip[ItemDraft](t, "item-draft")
	roundTrip[CIDigest](t, "ci-digest")
	roundTrip[ProjectPlan](t, "project-plan")
	roundTrip[QueueView](t, "queue-view")
}

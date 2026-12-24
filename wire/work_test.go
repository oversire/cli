package wire

import "testing"

func TestWorkFixtures(t *testing.T) {
	roundTrip[NeedsList](t, "needs-list")
	roundTrip[NeedsSnooze](t, "needs-snooze")
	roundTrip[Snooze](t, "snooze")
	roundTrip[CatchUp](t, "catch-up")
	roundTrip[CatchConfirm](t, "catch-confirm")
}

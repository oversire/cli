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

func TestNoticeFixtures(t *testing.T) {
	roundTrip[Notice](t, "notice")
	roundTrip[NoticesPage](t, "notices-page")
	roundTrip[NoticeFrame](t, "notice-frame")
	roundTrip[NoticeRemovedFrame](t, "notice-removed-frame")
	roundTrip[ClientState](t, "client-state")
	roundTrip[NoticePress](t, "notice-press")
	roundTrip[Handoff](t, "handoff")
	roundTrip[HandoffRef](t, "handoff-ref")
	roundTrip[NoticeSettings](t, "notice-settings")
	roundTrip[StatusLight](t, "status-light")
	roundTrip[StatusLightFrame](t, "status-light-frame")
	roundTrip[Popover](t, "popover")
	roundTrip[OpenInRequest](t, "open-in-request")
}

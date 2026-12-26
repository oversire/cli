package wire

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReviewFixtures(t *testing.T) {
	roundTrip[ReviewsPage](t, "reviews-page")
	roundTrip[ReviewDetail](t, "review-detail")
	roundTrip[BackfillRequest](t, "backfill-request")
	roundTrip[BackfillResult](t, "backfill-result")
	roundTrip[FileDiff](t, "file-diff")
	roundTrip[CommentDraft](t, "comment-draft")
	roundTrip[CommentEdit](t, "comment-edit")
	roundTrip[CommentReply](t, "comment-reply")
	roundTrip[ViewedMark](t, "viewed-mark")
	roundTrip[SubmitReview](t, "submit-review")
	roundTrip[ReviewRound](t, "review-round")
	roundTrip[ReviewReady](t, "review-ready")
	roundTrip[MergeRequest](t, "merge-request")
	roundTrip[MergeResult](t, "merge-result")
	roundTrip[PlanDoc](t, "plan-doc")
	roundTrip[ReviewEvent](t, "review-event")
	roundTrip[PRUpdate](t, "pr-update")
	roundTrip[PRUpdateResult](t, "pr-update-result")
	roundTrip[ReviewLinks](t, "review-links")
}

// OVERSIRE-789: an app before the rename sends landMerges. shipMerges wins, and Marshal writes only shipMerges.
func TestProjectReviewReadsOldLandMerges(t *testing.T) {
	var old ProjectReview
	if err := json.Unmarshal([]byte(`{"project":"P","landMerges":true}`), &old); err != nil || !old.ShipMerges || old.Project != "P" {
		t.Fatal(err, old)
	}
	var both ProjectReview
	if err := json.Unmarshal([]byte(`{"shipMerges":false,"landMerges":true}`), &both); err != nil || both.ShipMerges {
		t.Fatal(err, both)
	}
	b, _ := json.Marshal(old)
	if !strings.Contains(string(b), `"shipMerges":true`) || strings.Contains(string(b), "landMerges") {
		t.Fatal(string(b))
	}
}

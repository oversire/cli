package review_test

import (
	"testing"

	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/obs/contracttest"
)

func TestReviewFixtures(t *testing.T) {
	contracttest.RoundTrip[review.ReviewsPage](t, "reviews-page")
	contracttest.RoundTrip[review.ReviewDetail](t, "review-detail")
	contracttest.RoundTrip[review.BackfillRequest](t, "backfill-request")
	contracttest.RoundTrip[review.BackfillResult](t, "backfill-result")
	contracttest.RoundTrip[review.FileDiff](t, "file-diff")
	contracttest.RoundTrip[review.CommentDraft](t, "comment-draft")
	contracttest.RoundTrip[review.CommentEdit](t, "comment-edit")
	contracttest.RoundTrip[review.CommentReply](t, "comment-reply")
	contracttest.RoundTrip[review.ViewedMark](t, "viewed-mark")
	contracttest.RoundTrip[review.SubmitReview](t, "submit-review")
	contracttest.RoundTrip[review.ReviewRound](t, "review-round")
	contracttest.RoundTrip[review.ReviewReady](t, "review-ready")
	contracttest.RoundTrip[review.MergeRequest](t, "merge-request")
	contracttest.RoundTrip[review.MergeResult](t, "merge-result")
	contracttest.RoundTrip[review.PlanDoc](t, "plan-doc")
	contracttest.RoundTrip[review.ReviewEvent](t, "review-event")
	contracttest.RoundTrip[review.PRUpdate](t, "pr-update")
	contracttest.RoundTrip[review.PRUpdateResult](t, "pr-update-result")
	contracttest.RoundTrip[review.ReviewLinks](t, "review-links")
}

func TestVerifyFixtures(t *testing.T) {
	contracttest.RoundTrip[review.PullRow](t, "pull-row")
}

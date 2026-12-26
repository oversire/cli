package wire

import (
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/work"
)

// The review types are in internal/code/review.
type (
	ReviewKind      = review.ReviewKind
	ReviewState     = review.ReviewState
	PRState         = review.PRState
	ReviewPR        = review.ReviewPR
	PullRow         = review.PullRow
	PRUpdate        = review.PRUpdate
	PRUpdateResult  = review.PRUpdateResult
	ReviewSummary   = review.ReviewSummary
	ReviewPart      = review.ReviewPart
	ReviewsPage     = review.ReviewsPage
	BackfillRequest = review.BackfillRequest
	BackfillResult  = review.BackfillResult
	FileDiff        = review.FileDiff
	ReviewComment   = review.ReviewComment
	ReviewRound     = review.ReviewRound
	PlanBlock       = review.PlanBlock
	PlanDoc         = review.PlanDoc
	ReviewDetail    = review.ReviewDetail
	CommentDraft    = review.CommentDraft
	CommentEdit     = review.CommentEdit
	CommentReply    = review.CommentReply
	ViewedMark      = review.ViewedMark
	SubmitReview    = review.SubmitReview
	ReviewReady     = review.ReviewReady
	MergeRequest    = review.MergeRequest
	MergeResult     = review.MergeResult
	ReviewEvent     = review.ReviewEvent
	ReviewLinks     = review.ReviewLinks
)

const (
	ReviewCode = review.ReviewCode
	ReviewPlan = review.ReviewPlan

	ReviewReadyState = review.ReviewReadyState
	ReviewWaiting    = review.ReviewWaiting
	ReviewConflict   = review.ReviewConflict
	ReviewMerged     = review.ReviewMerged

	ReviewModePR = review.ReviewModePR
	PROpen       = review.PROpen
)

type (
	ProjectReview = settings.ProjectReview
)

// NotPushed is a base branch with local commits that its upstream does not have.
type NotPushed = work.NotPushed

type MergeCaller = session.MergeCaller

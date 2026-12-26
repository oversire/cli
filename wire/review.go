package wire

import (
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/work"
)

// The review types are in internal/code/review.
type (
	ReviewKind        = review.ReviewKind
	ReviewState       = review.ReviewState
	ReviewMode        = review.ReviewMode
	PRState           = review.PRState
	ReviewPR          = review.ReviewPR
	PullRow           = review.PullRow
	PRUpdate          = review.PRUpdate
	PRUpdateResult    = review.PRUpdateResult
	ReviewRepo        = review.ReviewRepo
	ReviewSummary     = review.ReviewSummary
	ReviewPart        = review.ReviewPart
	ReviewsPage       = review.ReviewsPage
	ReviewMachine     = review.ReviewMachine
	BackfillRequest   = review.BackfillRequest
	BackfillResult    = review.BackfillResult
	ReviewFile        = review.ReviewFile
	FileDiff          = review.FileDiff
	Anchor            = review.Anchor
	ReviewComment     = review.ReviewComment
	ReviewRound       = review.ReviewRound
	PlanBlock         = review.PlanBlock
	PlanSubitem       = review.PlanSubitem
	PlanDoc           = review.PlanDoc
	ReviewDetail      = review.ReviewDetail
	CommentDraft      = review.CommentDraft
	CommentEdit       = review.CommentEdit
	CommentReply      = review.CommentReply
	ViewedMark        = review.ViewedMark
	SubmitReview      = review.SubmitReview
	ReviewReady       = review.ReviewReady
	MergeRequest      = review.MergeRequest
	RepoMerge         = review.RepoMerge
	MergeResult       = review.MergeResult
	ReviewEvent       = review.ReviewEvent
	ReviewLinks       = review.ReviewLinks
	ReviewChangesLink = review.ReviewChangesLink
	ReviewFileLink    = review.ReviewFileLink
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
	PRMerged     = review.PRMerged
	PRClosed     = review.PRClosed

	ApprovalStaleHeads  = review.ApprovalStaleHeads
	ApprovalStaleWorked = review.ApprovalStaleWorked

	DiffAdd = review.DiffAdd
	DiffDel = review.DiffDel

	CommentPending   = review.CommentPending
	CommentSubmitted = review.CommentSubmitted
	CommentAnswered  = review.CommentAnswered

	VerdictRequestChanges = review.VerdictRequestChanges
	VerdictApprove        = review.VerdictApprove

	DeliveryNewSession = review.DeliveryNewSession

	MergeMerged = review.MergeMerged

	EventReviewReady  = review.EventReviewReady
	EventReviewMerged = review.EventReviewMerged
)

type (
	ProjectReview     = settings.ProjectReview
	ProjectReviewRepo = settings.ProjectReviewRepo
)

// NotPushed is a base branch with local commits that its upstream does not have.
type NotPushed = work.NotPushed

type MergeCaller = session.MergeCaller

const (
	FileModified = code.FileModified
	FileDeleted  = code.FileDeleted
)

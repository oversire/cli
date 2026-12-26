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
	ReviewSession     = review.ReviewSession
	ReviewCommit      = review.ReviewCommit
	ReviewRepo        = review.ReviewRepo
	ReviewHead        = review.ReviewHead
	ReviewApproval    = review.ReviewApproval
	ReviewSummary     = review.ReviewSummary
	ReviewPart        = review.ReviewPart
	ReviewsPage       = review.ReviewsPage
	ReviewMachine     = review.ReviewMachine
	LandedSource      = review.LandedSource
	LandedRepo        = review.LandedRepo
	BackfillRequest   = review.BackfillRequest
	BackfillRow       = review.BackfillRow
	BackfillResult    = review.BackfillResult
	ReviewFile        = review.ReviewFile
	DiffLine          = review.DiffLine
	DiffHunk          = review.DiffHunk
	FileDiff          = review.FileDiff
	Anchor            = review.Anchor
	ReviewComment     = review.ReviewComment
	Delivery          = review.Delivery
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
	MergeOutcome      = review.MergeOutcome
	RepoMerge         = review.RepoMerge
	MergeResult       = review.MergeResult
	ReviewEvent       = review.ReviewEvent
	ReviewLinks       = review.ReviewLinks
	ReviewChangesLink = review.ReviewChangesLink
	ReviewFileLink    = review.ReviewFileLink
	ReviewLandedLink  = review.ReviewLandedLink
)

const (
	ReviewCode = review.ReviewCode
	ReviewPlan = review.ReviewPlan

	ReviewReadyState = review.ReviewReadyState
	ReviewWaiting    = review.ReviewWaiting
	ReviewConflict   = review.ReviewConflict
	ReviewMerged     = review.ReviewMerged

	MergeFastForward = review.MergeFastForward
	MergeRebase      = review.MergeRebase
	MergeConflict    = review.MergeConflict

	ReviewSessionIdle    = review.ReviewSessionIdle
	ReviewSessionWorking = review.ReviewSessionWorking
	ReviewSessionEnded   = review.ReviewSessionEnded
	ReviewSessionNone    = review.ReviewSessionNone

	ReviewModeLocal = review.ReviewModeLocal
	ReviewModePR    = review.ReviewModePR
	PROpen          = review.PROpen
	PRMerged        = review.PRMerged
	PRClosed        = review.PRClosed

	ApprovalStaleHeads  = review.ApprovalStaleHeads
	ApprovalStaleWorked = review.ApprovalStaleWorked

	LandedMerge  = review.LandedMerge
	LandedReflog = review.LandedReflog
	LandedCount  = review.LandedCount
	LandedNone   = review.LandedNone

	DiffCtx = review.DiffCtx
	DiffAdd = review.DiffAdd
	DiffDel = review.DiffDel

	CommentPending   = review.CommentPending
	CommentSubmitted = review.CommentSubmitted
	CommentAnswered  = review.CommentAnswered

	VerdictRequestChanges = review.VerdictRequestChanges
	VerdictApprove        = review.VerdictApprove

	DeliverySent       = review.DeliverySent
	DeliveryQueued     = review.DeliveryQueued
	DeliveryNewSession = review.DeliveryNewSession
	DeliveryNone       = review.DeliveryNone

	MergeMerged  = review.MergeMerged
	MergeRebased = review.MergeRebased
	MergeStopped = review.MergeStopped
	MergeSkipped = review.MergeSkipped

	EventReviewReady    = review.EventReviewReady
	EventReviewChanged  = review.EventReviewChanged
	EventReviewMerged   = review.EventReviewMerged
	EventReviewConflict = review.EventReviewConflict
)

type (
	ProjectReview     = settings.ProjectReview
	ProjectReviewRepo = settings.ProjectReviewRepo
)

// NotPushed is a base branch with local commits that its upstream does not have.
type NotPushed = work.NotPushed

type MergeCaller = session.MergeCaller

// FileStatus: A, M, D or R.
type FileStatus = code.FileStatus

const (
	FileAdded    = code.FileAdded
	FileModified = code.FileModified
	FileDeleted  = code.FileDeleted
	FileRenamed  = code.FileRenamed
)

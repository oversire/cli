package wire

import "github.com/oversire/cli/internal/tracker/work"

// The answers about items, epics and the rows that wait for the user, which internal/tracker/work holds.
type (
	NeedsKind      = work.NeedsKind
	NeedsAct       = work.NeedsAct
	NeedsRow       = work.NeedsRow
	NeedsList      = work.NeedsList
	NeedsSnooze    = work.NeedsSnooze
	Snooze         = work.Snooze
	CatchMark      = work.CatchMark
	CatchAction    = work.CatchAction
	CatchUp        = work.CatchUp
	CatchNow       = work.CatchNow
	CatchRow       = work.CatchRow
	CatchPending   = work.CatchPending
	CatchCounts    = work.CatchCounts
	CatchLine      = work.CatchLine
	CatchWords     = work.CatchWords
	CatchStatus    = work.CatchStatus
	CatchStep      = work.CatchStep
	CatchRecap     = work.CatchRecap
	CatchConfirm   = work.CatchConfirm
	ItemRow        = work.ItemRow
	ItemList       = work.ItemList
	ItemView       = work.ItemView
	ItemDeleted    = work.ItemDeleted
	SubItemRow     = work.SubItemRow
	LastComment    = work.LastComment
	ItemComment    = work.ItemComment
	ItemAttachment = work.ItemAttachment
	ItemRelated    = work.ItemRelated
	ParentInfo     = work.ParentInfo
	EpicInfo       = work.EpicInfo
	ProjectRow     = work.ProjectRow
	ProjectList    = work.ProjectList
	EpicRow        = work.EpicRow
	EpicView       = work.EpicView
	ItemDraft      = work.ItemDraft
	CIDigest       = work.CIDigest
	MemoryEntry    = work.MemoryEntry
	ProjectMemory  = work.ProjectMemory
)

const (
	NeedsQuestion     = work.NeedsQuestion
	NeedsPermission   = work.NeedsPermission
	NeedsGate         = work.NeedsGate
	NeedsInput        = work.NeedsInput
	NeedsBlocked      = work.NeedsBlocked
	NeedsStepEnded    = work.NeedsStepEnded
	NeedsRoundLimit   = work.NeedsRoundLimit
	NeedsUsageLimit   = work.NeedsUsageLimit
	NeedsStuck        = work.NeedsStuck
	NeedsNotFinished  = work.NeedsNotFinished
	NeedsOpenSubItems = work.NeedsOpenSubItems
	NeedsDone         = work.NeedsDone
	NeedsRunFailed    = work.NeedsRunFailed
	NeedsRunsStuck    = work.NeedsRunsStuck
	NeedsReview       = work.NeedsReview
	NeedsMention      = work.NeedsMention
)

const (
	CatchMerged  = work.CatchMerged
	CatchFailed  = work.CatchFailed
	CatchYours   = work.CatchYours
	CatchWorks   = work.CatchWorks
	CatchTodo    = work.CatchTodo
	CatchRelease = work.CatchRelease
	CatchNote    = work.CatchNote
)

const (
	CatchReviewCode = work.CatchReviewCode
	CatchReviewPlan = work.CatchReviewPlan
	CatchAnswer     = work.CatchAnswer
	CatchContinue   = work.CatchContinue
)

const (
	CatchPendingReview    = work.CatchPendingReview
	CatchPendingQuestion  = work.CatchPendingQuestion
	CatchPendingChoice    = work.CatchPendingChoice
	CatchPendingNotPushed = work.CatchPendingNotPushed
)

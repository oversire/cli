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
	CatchUp        = work.CatchUp
	CatchNow       = work.CatchNow
	CatchRow       = work.CatchRow
	CatchPending   = work.CatchPending
	CatchCounts    = work.CatchCounts
	CatchLine      = work.CatchLine
	CatchStatus    = work.CatchStatus
	CatchStep      = work.CatchStep
	CatchRecap     = work.CatchRecap
	CatchConfirm   = work.CatchConfirm
	ItemRow        = work.ItemRow
	ItemList       = work.ItemList
	ItemView       = work.ItemView
	ItemComment    = work.ItemComment
	ItemAttachment = work.ItemAttachment
	ProjectRow     = work.ProjectRow
	ProjectList    = work.ProjectList
	EpicRow        = work.EpicRow
	EpicView       = work.EpicView
	ItemDraft      = work.ItemDraft
	CIDigest       = work.CIDigest
	ProjectMemory  = work.ProjectMemory
)

const (
	NeedsQuestion   = work.NeedsQuestion
	NeedsPermission = work.NeedsPermission
	NeedsInput      = work.NeedsInput
	NeedsMention    = work.NeedsMention
)

const (
	CatchFailed  = work.CatchFailed
	CatchYours   = work.CatchYours
	CatchRelease = work.CatchRelease
	CatchNote    = work.CatchNote
)

const (
	CatchPendingReview = work.CatchPendingReview
	CatchPendingChoice = work.CatchPendingChoice
)

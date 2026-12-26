package wire

import (
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code/arbor"
	"github.com/oversire/cli/internal/code/gitwatch"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/usage/prices"
	"github.com/oversire/cli/internal/vendors"
)

// ProviderEvent is a hint that a subject changed (provider-event.json).
type (
	ProviderEvent = vendors.ProviderEvent
	EventSummary  = vendors.EventSummary
)

// EventsPage is the answer of GET /v1/events?after=<seq>.
type EventsPage struct {
	Events    []ProviderEvent `json:"events"`
	Head      int64           `json:"head"`
	Next      int64           `json:"next"`
	More      bool            `json:"more"`
	Truncated bool            `json:"truncated"`
}

// ActorType says who did it (event.json).
type ActorType = event.ActorType

const (
	ActorHuman    = event.ActorHuman
	ActorAgent    = event.ActorAgent
	ActorSystem   = event.ActorSystem
	ActorProvider = event.ActorProvider
)

const (
	MaxEventSummary = event.MaxSummary
	MaxEventPayload = event.MaxPayload
)

// EventDraft is one row of the events table before the home daemon gets it (event.json).
type EventDraft = event.Draft

// Event is one row of the events table: a draft plus its place on the daemon that answers.
type Event = event.Record

// EventCatalog is contract/schema/event-kinds.json. Tests check rows against it.
type EventCatalog = event.Catalog

var LoadEventCatalog = event.LoadCatalog

// EventQuery is the URL query of GET /v1/items/{key}/events.
type EventQuery struct {
	Item  string
	Tree  bool
	After int64
	Kinds []string
	Limit int
}

// EventPage is the answer of GET /v1/items/{key}/events.
type EventPage struct {
	Events []Event `json:"events"`
	Next   int64   `json:"next"`
	Head   int64   `json:"head"`
	More   bool    `json:"more"`
}

// EventAppend is the body of POST /v1/events.
type EventAppend struct {
	Events []EventDraft `json:"events"`
}

type EventAppendResult struct {
	Accepted int   `json:"accepted"`
	Head     int64 `json:"head"`
}

// ItemLink is the parent of an item, from the tracker.
type ItemLink = source.ItemLink

// ItemLinks is the body of POST /v1/events/links.
type ItemLinks struct {
	Links []ItemLink `json:"links"`
}

// The kinds of contract/schema/event-kinds.json that the daemon writes.
const (
	KindSessionStarted            = session.KindSessionStarted
	KindSessionEnded              = session.KindSessionEnded
	KindSessionClaimed            = session.KindSessionClaimed
	KindSessionAccountSet         = session.KindSessionAccountSet
	KindTurnStarted               = session.KindTurnStarted
	KindTurnEnded                 = session.KindTurnEnded
	KindHooksRepaired             = session.KindHooksRepaired
	KindArborStarted              = arbor.KindArborStarted
	KindArborWorkspaceAdded       = arbor.KindArborWorkspaceAdded
	KindDaemonMoved               = "daemon.moved"
	KindDaemonUpdated             = "daemon.updated"
	KindDaemonUpdateFailed        = "daemon.update_failed"
	KindTurnInterrupted           = session.KindTurnInterrupted
	KindWaitStarted               = session.KindWaitStarted
	KindWaitEnded                 = session.KindWaitEnded
	KindContextCompacted          = session.KindContextCompacted
	KindSubagentEnded             = session.KindSubagentEnded
	KindReviewReady               = "review.ready"
	KindArtifactWaiting           = "artifact.waiting"
	KindArtifactShared            = "artifact.shared"
	KindArtifactExported          = "artifact.exported"
	KindArtifactShareCreated      = "artifact.share_created"
	KindArtifactShareRevoked      = "artifact.share_revoked"
	KindArtifactMoved             = "artifact.moved"
	KindArtifactTicketAdded       = "artifact.ticket_added"
	KindArtifactTicketRemoved     = "artifact.ticket_removed"
	KindArtifactCommentAdded      = "artifact.comment.added"
	KindArtifactFeedbackSubmitted = "artifact.feedback.submitted"
	KindArtifactCommentReplied    = "artifact.comment.replied"
	KindArtifactCommentResolved   = "artifact.comment.resolved"
	KindArtifactSessionLinked     = "artifact.session.linked"
	KindArtifactFeedbackDelivered = "artifact.feedback.delivered"
	KindPromptSubmitted           = session.KindPromptSubmitted
	KindQuestionAnswered          = session.KindQuestionAnswered
	KindReviewSubmitted           = "review.submitted"
	KindReviewApproved            = "review.approved"
	KindReviewUnapproved          = "review.unapproved"
	KindReviewViewed              = "review.viewed"
	KindReviewUnviewed            = "review.unviewed"
	KindItemShipped               = "item.shipped"
	KindPlanStarted               = "plan.started"
	KindWorktreeAdded             = gitwatch.KindWorktreeAdded
	KindWorktreeRemoved           = gitwatch.KindWorktreeRemoved
	KindGitCommit                 = gitwatch.KindGitCommit
	KindGitRebase                 = gitwatch.KindGitRebase
	KindGitReset                  = gitwatch.KindGitReset
	KindGitMerge                  = gitwatch.KindGitMerge
	KindGitPush                   = gitwatch.KindGitPush
	KindQueuePicked               = "queue.picked"
	KindQueueHeld                 = "queue.held"
	KindQueueAdded                = "queue.added"
	KindQueuePinned               = "queue.pinned"
	KindAutopilotTurnedOn         = "autopilot.turned_on"
	KindAutopilotTurnedOff        = "autopilot.turned_off"
	KindAutopilotPaused           = "autopilot.paused"
	KindAutopilotResumed          = "autopilot.resumed"
	KindAutopilotDeclined         = "autopilot.declined"
	KindAutopilotPausedAll        = "autopilot.paused_all"
	KindAutopilotResumedAll       = "autopilot.resumed_all"
	KindAutopilotItemStarted      = "autopilot.item_started"
	KindAutopilotItemSkipped      = "autopilot.item_skipped"
	KindAutopilotItemStopped      = "autopilot.item_stopped"
	KindAutopilotItemMerged       = "autopilot.item_merged"
	KindRunbookStepStarted        = "runbook.step_started"
	KindRunbookStepEnded          = "runbook.step_ended"
	KindRunbookChanged            = "runbook.changed"
	KindAutomationRan             = "automation.ran"
	KindGroomApplied              = "groom.applied"
	KindGroomUndone               = "groom.undone"
	KindGroupHomeChanged          = fleet.KindGroupHomeChanged
	KindGroupHomeRecovered        = fleet.KindGroupHomeRecovered
	KindSweepApplied              = "sweep.applied"
	KindWorkerStarted             = "worker.started"
	KindWorkerAnswered            = "worker.answered"
	KindWorkerNudged              = "worker.nudged"
	KindWorkerEscalated           = "worker.escalated"
	KindWorkerDone                = "worker.done"
	KindConductStarted            = "conduct.started"
	KindConductWorkerStarted      = "conduct.worker_started"
	KindConductWorkerReported     = "conduct.worker_reported"
	KindConductMerged             = "conduct.merged"
	KindConductPaused             = "conduct.paused"
	KindConductResumed            = "conduct.resumed"
	KindConductFinished           = "conduct.finished"
	KindLinkOpened                = fleet.KindLinkOpened
	KindAppOpened                 = "app.opened"
	KindDevicePaired              = fleet.KindDevicePaired
	KindDeviceRevoked             = fleet.KindDeviceRevoked
	KindDeviceAccessChanged       = fleet.KindDeviceAccessChanged
	KindSettingsChanged           = settings.KindSettingsChanged
	KindProjectSettingsChanged    = settings.KindProjectSettingsChanged
	KindSessionLimited            = session.KindSessionLimited
	KindSessionResumed            = session.KindSessionResumed
	KindSessionResumePlanned      = session.KindSessionResumePlanned
	KindSessionResumeCanceled     = session.KindSessionResumeCanceled
	KindVendorCall                = vendors.KindVendorCall
	KindVendorInstalled           = vendors.KindVendorInstalled
	KindVendorRemoved             = vendors.KindVendorRemoved
	KindSnapAdded                 = "snap.added"
	KindSnapSent                  = "snap.sent"
)

// The kinds of a vendor account and of a price. Contract: event-kinds.json. The agent kinds are in agent.go.
const (
	KindAccountChanged = vendors.KindAccountChanged
	KindAccountRemoved = vendors.KindAccountRemoved
	KindPriceChanged   = prices.KindPriceChanged
)

// The approval and Keep going kinds. Contract: approvals.json.
const (
	KindApprovalAllowed   = session.KindApprovalAllowed
	KindApprovalHeld      = session.KindApprovalHeld
	KindKeepGoingAnswered = session.KindKeepGoingAnswered
	KindKeepGoingSkipped  = session.KindKeepGoingSkipped
)

// The cloud alert kinds. Contract: alerts.json.
const (
	KindAlertSent           = "alert.sent"
	KindAlertSkipped        = "alert.skipped"
	KindAlertChannelAdded   = "alert.channel_added"
	KindAlertChannelRemoved = "alert.channel_removed"
	KindAlertChannelTested  = "alert.channel_tested"
	KindAlertChannelPaused  = "alert.channel_paused"
)

// The pace kinds. Contract: pace.json.
const (
	KindPaceChanged = "pace.changed"
	KindPaceHeld    = "pace.held"
	KindPaceParked  = "pace.parked"
	KindPaceWoke    = "pace.woke"
)

// The Verify kinds. Contract: verify-run.json.
const (
	KindVerifyRunEnded           = checks.KindVerifyRunEnded
	KindVerifyRunStalled         = checks.KindVerifyRunStalled
	KindVerifyStatusPosted       = checks.KindVerifyStatusPosted
	KindVerifyToolchainInstalled = checks.KindVerifyToolchainInstalled
	KindVerifyDepsInstalled      = checks.KindVerifyDepsInstalled
	KindVerifyFindingOpened      = checks.KindVerifyFindingOpened
	KindVerifyFindingChanged     = checks.KindVerifyFindingChanged
	KindVerifyMapChanged         = checks.KindVerifyMapChanged
)

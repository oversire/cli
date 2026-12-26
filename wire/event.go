package wire

import (
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code/arbor"
	"github.com/oversire/cli/internal/code/gitwatch"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/conduct"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/flow/snap"
	"github.com/oversire/cli/internal/flow/worker"
	"github.com/oversire/cli/internal/notify/alerts"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/groom"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/usage/prices"
	"github.com/oversire/cli/internal/vendors"
)

// ProviderEvent is a hint that a subject changed (provider-event.json).
type (
	ProviderEvent = vendors.ProviderEvent
	EventSummary  = vendors.EventSummary
	EventsPage    = vendors.EventsPage
)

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
type EventQuery = event.EventQuery

// EventPage is the answer of GET /v1/items/{key}/events.
type EventPage = event.EventPage

// The body of POST /v1/events.
//
//contract:event
type EventAppend struct {
	Events []EventDraft `json:"events" contract:"maxItems=500"`
}

// The answer of POST /v1/events. accepted counts the new rows; a repeat id is not new.
//
//contract:event
type EventAppendResult struct {
	Accepted int   `json:"accepted" contract:"minimum=0"`
	Head     int64 `json:"head" contract:"minimum=0"`
}

// ItemLink is the parent of an item, from the tracker.
type ItemLink = source.ItemLink

// The body of POST /v1/events/links. The app sends the parent of each item after a tracker poll. The daemon sets
// parentItem on the old rows again.
//
//contract:event
type ItemLinks struct {
	Links []ItemLink `json:"links" contract:"maxItems=2000"`
}

// The kinds of contract/schema/event-kinds.json that the daemon writes.
const (
	KindSessionStarted         = session.KindSessionStarted
	KindSessionEnded           = session.KindSessionEnded
	KindSessionClaimed         = session.KindSessionClaimed
	KindSessionAccountSet      = session.KindSessionAccountSet
	KindTurnStarted            = session.KindTurnStarted
	KindTurnEnded              = session.KindTurnEnded
	KindHooksRepaired          = session.KindHooksRepaired
	KindArborStarted           = arbor.KindArborStarted
	KindArborWorkspaceAdded    = arbor.KindArborWorkspaceAdded
	KindTurnInterrupted        = session.KindTurnInterrupted
	KindWaitStarted            = session.KindWaitStarted
	KindWaitEnded              = session.KindWaitEnded
	KindContextCompacted       = session.KindContextCompacted
	KindSubagentEnded          = session.KindSubagentEnded
	KindReviewReady            = review.KindReviewReady
	KindPromptSubmitted        = session.KindPromptSubmitted
	KindQuestionAnswered       = session.KindQuestionAnswered
	KindReviewSubmitted        = review.KindReviewSubmitted
	KindReviewApproved         = review.KindReviewApproved
	KindReviewUnapproved       = review.KindReviewUnapproved
	KindReviewViewed           = review.KindReviewViewed
	KindReviewUnviewed         = review.KindReviewUnviewed
	KindItemShipped            = review.KindItemShipped
	KindPlanStarted            = launch.KindPlanStarted
	KindWorktreeAdded          = gitwatch.KindWorktreeAdded
	KindWorktreeRemoved        = gitwatch.KindWorktreeRemoved
	KindGitCommit              = gitwatch.KindGitCommit
	KindGitRebase              = gitwatch.KindGitRebase
	KindGitReset               = gitwatch.KindGitReset
	KindGitMerge               = gitwatch.KindGitMerge
	KindGitPush                = gitwatch.KindGitPush
	KindQueuePicked            = queue.KindQueuePicked
	KindQueueHeld              = queue.KindQueueHeld
	KindQueueAdded             = queue.KindQueueAdded
	KindQueuePinned            = queue.KindQueuePinned
	KindAutopilotTurnedOn      = queue.KindAutopilotTurnedOn
	KindAutopilotTurnedOff     = queue.KindAutopilotTurnedOff
	KindAutopilotPaused        = queue.KindAutopilotPaused
	KindAutopilotResumed       = queue.KindAutopilotResumed
	KindAutopilotDeclined      = queue.KindAutopilotDeclined
	KindAutopilotPausedAll     = queue.KindAutopilotPausedAll
	KindAutopilotResumedAll    = queue.KindAutopilotResumedAll
	KindAutopilotItemStarted   = queue.KindAutopilotItemStarted
	KindAutopilotItemSkipped   = queue.KindAutopilotItemSkipped
	KindAutopilotItemStopped   = queue.KindAutopilotItemStopped
	KindAutopilotItemMerged    = queue.KindAutopilotItemMerged
	KindRunbookStepStarted     = runbook.KindRunbookStepStarted
	KindRunbookStepEnded       = runbook.KindRunbookStepEnded
	KindRunbookChanged         = runbook.KindRunbookChanged
	KindAutomationRan          = "automation.ran"
	KindGroomApplied           = groom.KindGroomApplied
	KindGroomUndone            = groom.KindGroomUndone
	KindGroupHomeChanged       = fleet.KindGroupHomeChanged
	KindGroupHomeRecovered     = fleet.KindGroupHomeRecovered
	KindSweepApplied           = groom.KindSweepApplied
	KindWorkerStarted          = worker.KindWorkerStarted
	KindWorkerAnswered         = worker.KindWorkerAnswered
	KindWorkerNudged           = worker.KindWorkerNudged
	KindWorkerEscalated        = worker.KindWorkerEscalated
	KindWorkerDone             = worker.KindWorkerDone
	KindConductStarted         = conduct.KindConductStarted
	KindConductWorkerStarted   = conduct.KindConductWorkerStarted
	KindConductWorkerReported  = conduct.KindConductWorkerReported
	KindConductMerged          = conduct.KindConductMerged
	KindConductPaused          = conduct.KindConductPaused
	KindConductResumed         = conduct.KindConductResumed
	KindConductFinished        = conduct.KindConductFinished
	KindLinkOpened             = fleet.KindLinkOpened
	KindAppOpened              = "app.opened"
	KindDevicePaired           = fleet.KindDevicePaired
	KindDeviceRevoked          = fleet.KindDeviceRevoked
	KindDeviceAccessChanged    = fleet.KindDeviceAccessChanged
	KindSettingsChanged        = settings.KindSettingsChanged
	KindProjectSettingsChanged = settings.KindProjectSettingsChanged
	KindSessionLimited         = session.KindSessionLimited
	KindSessionResumed         = session.KindSessionResumed
	KindSessionResumePlanned   = session.KindSessionResumePlanned
	KindSessionResumeCanceled  = session.KindSessionResumeCanceled
	KindVendorCall             = vendors.KindVendorCall
	KindVendorInstalled        = vendors.KindVendorInstalled
	KindVendorRemoved          = vendors.KindVendorRemoved
	KindSnapAdded              = snap.KindSnapAdded
	KindSnapSent               = snap.KindSnapSent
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
	KindAlertSent           = alerts.KindAlertSent
	KindAlertSkipped        = alerts.KindAlertSkipped
	KindAlertChannelAdded   = alerts.KindAlertChannelAdded
	KindAlertChannelRemoved = alerts.KindAlertChannelRemoved
	KindAlertChannelTested  = alerts.KindAlertChannelTested
	KindAlertChannelPaused  = alerts.KindAlertChannelPaused
)

// The pace kind that automation writes. Contract: pace.json.
const KindPaceHeld = pace.KindPaceHeld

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

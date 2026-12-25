package wire

import (
	"encoding/json"
	"time"
)

// ProviderEvent is a hint that a subject changed (provider-event.json).
type ProviderEvent struct {
	ID       string        `json:"id"`
	Schema   int           `json:"schema"`
	Provider string        `json:"provider"`
	Account  AccountID     `json:"account"`
	Kind     string        `json:"kind"`
	Action   string        `json:"action"`
	Subject  SubjectRef    `json:"subject"`
	At       time.Time     `json:"at"`
	Summary  *EventSummary `json:"summary,omitempty"`
}

type EventSummary struct {
	Title      string `json:"title,omitempty"`
	Status     string `json:"status,omitempty"`
	Conclusion string `json:"conclusion,omitempty"`
	Actor      string `json:"actor,omitempty"`
}

// EventsPage is the answer of GET /v1/events?after=<seq>.
type EventsPage struct {
	Events    []ProviderEvent `json:"events"`
	Head      int64           `json:"head"`
	Next      int64           `json:"next"`
	More      bool            `json:"more"`
	Truncated bool            `json:"truncated"`
}

func SessionSubject(r SessionRef) SubjectRef {
	b, _ := json.Marshal(r)
	return SubjectRef{Kind: "session", Ref: b}
}

// ActorType says who did it (event.json).
type ActorType string

const (
	ActorHuman    ActorType = "human"
	ActorAgent    ActorType = "agent"
	ActorSystem   ActorType = "system"
	ActorProvider ActorType = "provider"
)

const (
	MaxEventSummary = 200
	MaxEventPayload = 4096
)

// EventDraft is one row of the events table before the home daemon gets it (event.json).
type EventDraft struct {
	ID         string          `json:"id"`
	At         time.Time       `json:"at"`
	Kind       string          `json:"kind"`
	Item       string          `json:"item,omitempty"`
	ParentItem string          `json:"parentItem,omitempty"`
	Project    string          `json:"project,omitempty"`
	Repo       string          `json:"repo,omitempty"`
	Machine    string          `json:"machine,omitempty"`
	Provider   string          `json:"provider,omitempty"`
	Session    string          `json:"session,omitempty"`
	Corr       string          `json:"corr,omitempty"`
	ActorType  ActorType       `json:"actorType"`
	Actor      string          `json:"actor"`
	OnBehalf   string          `json:"onBehalf,omitempty"`
	Via        string          `json:"via"`
	Summary    string          `json:"summary"`
	Payload    json.RawMessage `json:"payload,omitempty"`
	Private    bool            `json:"private,omitempty"`
	Trace      string          `json:"trace,omitempty"` // the work that made the row
	Cause      string          `json:"cause,omitempty"` // the id of the event that caused the row
}

// Event is one row of the events table: a draft plus its place on the daemon that answers.
type Event struct {
	Seq    int64     `json:"seq"`
	SeenAt time.Time `json:"seenAt"`
	EventDraft
}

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

// EventFrame is the WebSocket frame {type: event}: one new row.
type EventFrame struct {
	Type  string `json:"type"`
	Event Event  `json:"event"`
}

// NewEventFrame makes the frame of a row.
func NewEventFrame(e Event) EventFrame { return EventFrame{Type: "event", Event: e} }

// ItemLink is the parent of an item, from the tracker. An empty parent: no parent now.
type ItemLink struct {
	Item   string `json:"item"`
	Parent string `json:"parent,omitempty"`
}

// ItemLinks is the body of POST /v1/events/links.
type ItemLinks struct {
	Links []ItemLink `json:"links"`
}

// The kinds of contract/schema/event-kinds.json that the daemon writes.
const (
	KindSessionStarted            = "session.started"
	KindSessionEnded              = "session.ended"
	KindSessionClaimed            = "session.claimed"
	KindSessionAccountSet         = "session.account_set"
	KindTurnStarted               = "turn.started"
	KindTurnEnded                 = "turn.ended"
	KindHooksRepaired             = "hooks.repaired"
	KindArborStarted              = "arbor.started"
	KindArborWorkspaceAdded       = "arbor.workspace_added"
	KindDaemonMoved               = "daemon.moved"
	KindDaemonUpdated             = "daemon.updated"
	KindDaemonUpdateFailed        = "daemon.update_failed"
	KindTurnInterrupted           = "turn.interrupted"
	KindWaitStarted               = "wait.started"
	KindWaitEnded                 = "wait.ended"
	KindContextCompacted          = "context.compacted"
	KindSubagentEnded             = "subagent.ended"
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
	KindPromptSubmitted           = "prompt.submitted"
	KindQuestionAnswered          = "question.answered"
	KindReviewSubmitted           = "review.submitted"
	KindReviewApproved            = "review.approved"
	KindReviewUnapproved          = "review.unapproved"
	KindReviewViewed              = "review.viewed"
	KindReviewUnviewed            = "review.unviewed"
	KindItemShipped               = "item.shipped"
	KindPlanStarted               = "plan.started"
	KindWorktreeAdded             = "worktree.added"
	KindWorktreeRemoved           = "worktree.removed"
	KindGitCommit                 = "git.commit"
	KindGitRebase                 = "git.rebase"
	KindGitReset                  = "git.reset"
	KindGitMerge                  = "git.merge"
	KindGitPush                   = "git.push"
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
	KindGroupHomeChanged          = "group.home_changed"
	KindGroupHomeRecovered        = "group.home_recovered"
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
	KindLinkOpened                = "link.opened"
	KindAppOpened                 = "app.opened"
	KindDevicePaired              = "device.paired"
	KindDeviceRevoked             = "device.revoked"
	KindDeviceAccessChanged       = "device.access_changed"
	KindSettingsChanged           = "settings.changed"
	KindProjectSettingsChanged    = "project.settings_changed"
	KindSessionLimited            = "session.limited"
	KindSessionResumed            = "session.resumed"
	KindSessionResumePlanned      = "session.resume_planned"
	KindSessionResumeCanceled     = "session.resume_canceled"
	KindVendorCall                = "vendor.call"
	KindVendorInstalled           = "vendor.installed"
	KindVendorRemoved             = "vendor.removed"
	KindSnapAdded                 = "snap.added"
	KindSnapSent                  = "snap.sent"
)

// The agent and account kinds. Contract: event-kinds.json. The app writes agent.changed from its own edits too.
const (
	KindAgentChanged     = "agent.changed"
	KindAgentRemoved     = "agent.removed"
	KindAccountChanged   = "account.changed"
	KindAccountRemoved   = "account.removed"
	KindAccountSecretSet = "account.secret_set"
	KindPriceChanged     = "price.changed"
)

// The approval and Keep going kinds. Contract: approvals.json.
const (
	KindApprovalAllowed   = "approval.allowed"
	KindApprovalHeld      = "approval.held"
	KindKeepGoingAnswered = "keepgoing.answered"
	KindKeepGoingSkipped  = "keepgoing.skipped"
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

// The agent account limit kinds. Contract: agent-account.json.
const (
	KindLimitsWarned       = "limits.warned"
	KindLimitsReached      = "limits.reached"
	KindLimitsReset        = "limits.reset"
	KindLimitsAcknowledged = "limits.acknowledged"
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
	KindVerifyRunEnded           = "verify.run.ended"
	KindVerifyRunStalled         = "verify.run.stalled"
	KindVerifyStatusPosted       = "verify.status.posted"
	KindVerifyToolchainInstalled = "verify.toolchain.installed"
	KindVerifyDepsInstalled      = "verify.deps.installed"
	KindVerifyFindingOpened      = "verify.finding.opened"
	KindVerifyFindingChanged     = "verify.finding.changed"
	KindVerifyMapChanged         = "verify.map.changed"
)

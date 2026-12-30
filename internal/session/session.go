// Package session holds the agent sessions on a machine: the session book, the account of each session and the types.
package session

import (
	"cmp"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/vendors"
)

// The refs of a tracker. internal/vendors holds them.
type (
	ProjectRef = vendors.ProjectRef
	ItemRef    = vendors.ItemRef
)

// An agent runtime workspace.
//
//contract:refs
type WorkspaceRef struct {
	Account vendors.AccountID `json:"account"`
	ID      string            `json:"id"`
}

//contract:refs
type SessionRef struct {
	Workspace WorkspaceRef `json:"workspace"`
	ID        string       `json:"id"`
}

func ItemSubject(r ItemRef) event.SubjectRef {
	b, _ := json.Marshal(r)
	return event.SubjectRef{Kind: "item", Ref: b}
}

func SessionSubject(r SessionRef) event.SubjectRef {
	b, _ := json.Marshal(r)
	return event.SubjectRef{Kind: "session", Ref: b}
}

// The session event kinds. Contract: event-kinds.json.
const (
	KindSessionStarted        = "session.started"
	KindSessionEnded          = "session.ended"
	KindSessionClaimed        = "session.claimed"
	KindSessionAccountSet     = "session.account_set"
	KindTurnStarted           = "turn.started"
	KindTurnEnded             = "turn.ended"
	KindTurnInterrupted       = "turn.interrupted"
	KindWaitStarted           = "wait.started"
	KindWaitEnded             = "wait.ended"
	KindContextCompacted      = "context.compacted"
	KindSubagentEnded         = "subagent.ended"
	KindHooksRepaired         = "hooks.repaired"
	KindPromptSubmitted       = "prompt.submitted"
	KindQuestionAnswered      = "question.answered"
	KindSessionLimited        = "session.limited"
	KindSessionResumed        = "session.resumed"
	KindSessionResumePlanned  = "session.resume_planned"
	KindSessionResumeCanceled = "session.resume_canceled"
)

// The approval and Keep going kinds. Contract: approvals.json.
const (
	KindApprovalAllowed   = "approval.allowed"
	KindApprovalHeld      = "approval.held"
	KindKeepGoingAnswered = "keepgoing.answered"
	KindKeepGoingSkipped  = "keepgoing.skipped"
)

// The same values as AgentSession.Phase. limited: the session stopped at a usage limit of its provider. `limit`
// tells the reset.
//
//contract:daemon
type SessionPhase string

const (
	PhaseStarting SessionPhase = "starting"
	PhaseWorking  SessionPhase = "working"
	PhaseWaiting  SessionPhase = "waiting"
	PhaseDone     SessionPhase = "done"
	PhaseFailed   SessionPhase = "failed"
	// PhaseLimited: the session stopped at a usage limit of its provider. Limit tells the reset.
	PhaseLimited SessionPhase = "limited"
)

// Why the session waits or stopped. monitoring: the session works, but only a background shell runs.
//
//contract:daemon
type SessionReason string

const (
	ReasonQuestion    SessionReason = "question"
	ReasonPermission  SessionReason = "permission"
	ReasonTurnEnd     SessionReason = "turnEnd"
	ReasonInterrupted SessionReason = "interrupted"
	ReasonError       SessionReason = "error"
	ReasonMonitoring  SessionReason = "monitoring"
)

// How a client shows a session. chat: the turns from agent-wire. terminal: the agent CLI in a terminal. Open set.
//
//contract:daemon
type SessionView string

const (
	SessionViewChat     SessionView = "chat"     // the turns from agent-wire
	SessionViewTerminal SessionView = "terminal" // the agent CLI in a terminal
)

// LimitResume is the state of the resume plan of a usage limit. Contract: daemon.json SessionLimit.resume.
type LimitResume string

const (
	LimitPlanned      LimitResume = "planned"      // the daemon resumes at resumeAt
	LimitUnknownReset LimitResume = "unknownReset" // the error has no reset time
	LimitOutOfRange   LimitResume = "outOfRange"   // the reset time is past or too far ahead
	LimitOff          LimitResume = "off"          // auto-resume is off or the session switch is off
	LimitStopped      LimitResume = "stopped"      // the cap of resumes in a row is reached
	LimitSent         LimitResume = "sent"         // the plugin sent the text
	LimitFailed       LimitResume = "failed"       // the resume did not go through
)

// LimitProviderPace is the SessionLimit.Provider of a session that OverSire parked at the reserve of the pace.
const LimitProviderPace = "pace"

// A usage limit of the provider of a session, and the plan to resume it. resume: planned: the daemon resumes at
// resumeAt. unknownReset: the error has no reset time. outOfRange: the reset time is past or too far ahead. off:
// auto-resume is off or the session switch is off. stopped: the cap of resumes in a row is reached. sent: the
// plugin sent the text. failed: the resume did not go through.
//
//contract:daemon
type SessionLimit struct {
	// The harness provider id, for example zai-coding-plan, or pace when OverSire parked the session.
	Provider string `json:"provider,omitempty"`
	// The vendor code, for example 1308.
	Code string `json:"code,omitempty"`
	// The vendor text.
	Message string `json:"message,omitempty" contract:"maxLength=300"`
	// The reset time. Absent: the reset time is not known.
	ResetsAt *time.Time  `json:"resetsAt,omitempty"`
	Resume   LimitResume `json:"resume"`
	// Only with planned.
	ResumeAt *time.Time `json:"resumeAt,omitempty"`
	// Resumes in a row.
	InRow int `json:"inRow" contract:"minimum=0"`
	// The cap of resumes in a row.
	Cap int `json:"cap" contract:"minimum=0"`
}

// Values of DaemonSession.Sources.
const (
	SessionSourceHook = "hook"
	SessionSourceOrca = "orca"
	SessionSourceWire = "wire"
)

// One agent session on the machine, merged from all sources.
//
//contract:daemon
type DaemonSession struct {
	// Stable on the machine. Orca: the pane key <tabId>:<leafId>. CLI: cli:<harness session id>. oversire runtime:
	// the session id s-….
	ID      string `json:"id" contract:"minLength=1"`
	Machine string `json:"machine" contract:"ref=MachineName"`
	// orca, oversire or cli (a harness outside a runtime). Open set.
	Runtime string `json:"runtime" contract:"minLength=1"`
	// An agent-wire harness name, for example claude or codex.
	Harness string `json:"harness" contract:"minLength=1"`
	// The Orca worktreeId, or the oversire workspace id.
	Workspace string `json:"workspace,omitempty"`
	// The Orca terminal handle (term_…).
	Terminal string `json:"terminal,omitempty"`
	// The harness session id (Claude session_id).
	HarnessSession string `json:"harnessSession,omitempty"`
	// The working folder of the agent.
	Cwd    string        `json:"cwd" contract:"minLength=1"`
	Repo   string        `json:"repo,omitempty"`
	Branch string        `json:"branch,omitempty"`
	State  SessionPhase  `json:"state"`
	Reason SessionReason `json:"reason,omitempty"`
	// The id of the open DaemonQuestion of the session.
	Question string `json:"question,omitempty"`
	// The last user prompt.
	Prompt string `json:"prompt,omitempty" contract:"maxLength=2000"`
	// The last agent message.
	LastMessage string `json:"lastMessage,omitempty" contract:"maxLength=4000"`
	// The start of the current state.
	StateSince time.Time `json:"stateSince"`
	// When the daemon first saw the session. A restart of the daemon keeps it.
	StartedAt *time.Time `json:"startedAt,omitempty"` // when the daemon first saw the session; a restart keeps it
	// The last change of any field.
	UpdatedAt time.Time `json:"updatedAt"`
	// The sources that gave data.
	Sources []string `json:"sources" contract:"items.enum=hook|orca|wire"`
	// The start key of the sessionStart order that made the session (LaunchRequest.key). A Plan session of many
	// items has a key with `+` between the item keys, for example plan:CAR-165+CAR-166.
	Key string `json:"key,omitempty" contract:"minLength=1 maxLength=200 pattern=^[a-z]+:[A-Za-z0-9._-]+(\\+[A-Za-z0-9._-]+)*$"` // the start key of the order that made the session
	// LaunchRequest.model of the start. Absent for a session that OverSire did not start.
	Model string `json:"model,omitempty" contract:"minLength=1 maxLength=200"`
	// LaunchRequest.effort of the start.
	Effort string `json:"effort,omitempty" contract:"minLength=1 maxLength=40"`
	// LaunchRequest.profile of the start: the OverSire agent name.
	Profile string `json:"profile,omitempty" contract:"minLength=1 maxLength=200"` // LaunchRequest.Profile: the OverSire agent name
	// The view of the session now. Absent: chat for the oversire runtime, terminal for the other runtimes. POST
	// /v1/sessions/{id}/handover changes it.
	View SessionView `json:"view,omitempty"` // empty: chat for the oversire runtime, terminal for the others
	// LaunchRequest.overseer of the start: the session id of the Claude session that oversees this session.
	Overseer string `json:"overseer,omitempty" contract:"minLength=1 maxLength=200"`
	// The AgentAccount id of the session (agent-account.json). Absent: the daemon does not know the account yet,
	// or the harness gives no account.
	Account string `json:"account,omitempty" contract:"ref=agent-account.AgentAccountID"` // the AgentAccount id; empty: not known
	// LaunchRequest.definedAccount of the start: the defined account (store.json AgentAccountDef id). Absent for a
	// session that OverSire did not start, or an agent with no account.
	DefinedAccount string `json:"definedAccount,omitempty" contract:"ref=store.AgentAccountDefID"`
	// The auto-approve and Keep going state of the session (approvals.json). Absent: the daemon has no data for
	// the session.
	Auto *SessionAuto `json:"auto,omitempty"` // the auto-approve and Keep going counts; nil: no data
	// The usage limit of the session and the resume plan. Absent: the session did not stop at a usage limit.
	Limit *SessionLimit `json:"limit,omitempty"` // the usage limit and the resume plan; nil: no limit
	// EnvKeys are the env keys of the start, for the session.started row. Not in the contract: the book keeps it in memory.
	EnvKeys []string `json:"-"`
}

// ForSchema gives the session as a client of schema version n reads it.
// For n < 3, a limited session is done with the error reason. The limit stays: an old reader ignores the key.
func (s DaemonSession) ForSchema(n int) DaemonSession {
	if n < 3 && s.State == PhaseLimited {
		s.State, s.Reason = PhaseDone, ReasonError
	}
	return s
}

// Limits of DaemonSession text fields, in characters.
const (
	MaxSessionPrompt      = 2000
	MaxSessionLastMessage = 4000
)

// Ref is the runtime reference of the session. The account is the local machine.
func (s DaemonSession) Ref() SessionRef {
	return SessionRef{Workspace: WorkspaceRef{Account: vendors.AccountID{Provider: s.Runtime, ID: "local"}, ID: s.Workspace}, ID: s.ID}
}

// Folder is the name of the working folder, or "".
func (s DaemonSession) Folder() string {
	if s.Cwd == "" {
		return ""
	}
	return filepath.Base(s.Cwd)
}

// Event is the hint row of a change of the session on a machine.
func (s DaemonSession) Event(id, machine, action string, at time.Time) vendors.ProviderEvent {
	acct := vendors.AccountID{Provider: s.Runtime, ID: machine}
	ws := s.Workspace
	if ws == "" {
		ws = s.Cwd
	}
	return vendors.ProviderEvent{
		ID: id, Schema: 1, Provider: s.Runtime, Account: acct, Kind: "session", Action: action,
		Subject: SessionSubject(SessionRef{Workspace: WorkspaceRef{Account: acct, ID: ws}, ID: s.ID}),
		At:      at,
		Summary: &vendors.EventSummary{Title: cmp.Or(s.Repo, s.Folder()), Status: string(s.State), Actor: s.Harness},
	}
}

// The answer of GET /v1/sessions.
//
//contract:daemon
type DaemonSessionsPage struct {
	Sessions []DaemonSession `json:"sessions"`
}

// One row of session.list.
//
//contract:daemon
type SessionRow struct {
	Machine string `json:"machine" contract:"ref=MachineName"`
	ID      string `json:"id" contract:"ref=DaemonSession/properties/id"`
	// The item key, when OverSire knows it.
	Key string `json:"key,omitempty"`
	// The start of the session key: work, plan, enhance or groom. Open set.
	Kind string `json:"kind,omitempty"` // the start of the session key, for example enhance
	// The title of the item, else the first line of the last prompt.
	Title string `json:"title,omitempty"` // the item title, else the first line of the prompt
	// On the machine of the caller.
	Local   bool        `json:"local"`
	Agent   string      `json:"agent" contract:"ref=DaemonSession/properties/harness"`
	Runtime string      `json:"runtime" contract:"ref=DaemonSession/properties/runtime"`
	Account string      `json:"account,omitempty" contract:"ref=DaemonSession/properties/account"`
	View    SessionView `json:"view,omitempty"`
	// A SessionPhase, or needsInput for a session that waits for an answer.
	State string `json:"state"`
	// The start of the current state.
	Since     time.Time `json:"since"`
	Repo      string    `json:"repo,omitempty"`
	Branch    string    `json:"branch,omitempty"`
	Workspace string    `json:"workspace,omitempty"`
	// The start of the last agent message.
	Message string        `json:"message,omitempty"`
	Auto    *SessionAuto  `json:"auto,omitempty"`
	Limit   *SessionLimit `json:"limit,omitempty"`
}

// The Claude account of a Claude session: the explicit record of oversire session account (source cli), or the
// launch that OverSire started with a defined account (source defined). account is the account name, the part
// after claude:.
//
//contract:artifact
type SessionAccount struct {
	Session string    `json:"session" contract:"minLength=1"`
	Account string    `json:"account" contract:"pattern=^[a-z0-9][a-z0-9-]{0,47}$"`
	Source  string    `json:"source" contract:"enum=cli|defined type=string"`
	At      time.Time `json:"at" contract:"format=date-time"`
}

// What ended a wait. answer: the user answered. prompt: a new prompt. agent: the agent continued. sessionEnd: the
// session ended. gone: the session is not on its machine any more, or the queue is clear.
//
//contract:alerts
type WaitEnd string

const (
	EndAnswer     WaitEnd = "answer"
	EndPrompt     WaitEnd = "prompt"
	EndAgent      WaitEnd = "agent"
	EndSessionEnd WaitEnd = "sessionEnd"
	EndGone       WaitEnd = "gone"
)

// ID makes the id of an event row: <source>:<parts joined by colons>.
func ID(source string, parts ...string) string {
	return source + ":" + strings.Join(parts, ":")
}

// AgentActor gives harness/model, or the harness alone.
func AgentActor(harness, model string) string {
	harness = cmp.Or(harness, "agent")
	if model == "" {
		return harness
	}
	return harness + "/" + model
}

// AgentMain is the value of the agent filter for the main session.
// The filter: "" = all agents, AgentMain = the main session, any other value = a subagent id.
const AgentMain = "main"

// YouSpan is one wait on you that the hook calls show: an approval or a question at the end of a turn.
// Session is the harness session id. usage stores it as a "you" span of the hooks.
type YouSpan struct {
	ID, Harness, Session, Sub, Name, Subagent, SubagentType string
	Start, End                                              time.Time
	Approx                                                  bool
}

// The AI summary of a session: GET and POST /v1/sessions/{id}/summary. The machine of the session keeps it.
//
//contract:daemon
type SessionSummary struct {
	Done      []string `json:"done"`
	Files     []string `json:"files"`
	Decisions []string `json:"decisions"`
	Questions []string `json:"questions"`
	// The time of the summary.
	At time.Time `json:"at"`
}

// A machine of the group that did not answer.
//
//contract:daemon
type OfflineMachine struct {
	Machine  string     `json:"machine" contract:"ref=MachineName"`
	LastSeen *time.Time `json:"lastSeen,omitempty"`
}

// The data of session.list: the sessions of each machine of the group.
//
//contract:daemon
type MachineSessions struct {
	Sessions []SessionRow     `json:"sessions"`
	Offline  []OfflineMachine `json:"offline,omitempty"`
}

type ResumeRequest struct {
	At *time.Time `json:"at,omitempty"`
}

// Go-only: RunnerSessionState is the state of a session of the oversire runtime.
//
//contract:work-order
type RunnerSessionState string

const (
	SessionQueued            RunnerSessionState = "queued"
	SessionStarting          RunnerSessionState = "starting"
	SessionWorking           RunnerSessionState = "working"
	SessionWaitingInput      RunnerSessionState = "waitingInput"
	SessionWaitingPermission RunnerSessionState = "waitingPermission"
	SessionDone              RunnerSessionState = "done"
	SessionFailed            RunnerSessionState = "failed"
)

// Ended is true for done and failed.
func (s RunnerSessionState) Ended() bool { return s == SessionDone || s == SessionFailed }

// Collection runner-sessions: a session of the oversire runtime on a runner (id = session.id). Only the hub writes
// it, from the session messages of the runner. The full transcript stays on the runner.
//
//contract:work-order
type RunnerSession struct {
	ID string `json:"id" contract:"minLength=1"`
	// The runner device id.
	Runner  string     `json:"runner" contract:"minLength=1"`
	Session SessionRef `json:"session" contract:"ref=refs.SessionRef"`
	// The sessionStart order.
	Order string `json:"order" contract:"minLength=1"`
	// The harness, for example claude.
	Agent  string             `json:"agent"`
	Repo   string             `json:"repo"`
	Branch string             `json:"branch,omitempty"`
	Item   *ItemRef           `json:"item,omitempty" contract:"ref=refs.ItemRef"`
	State  RunnerSessionState `json:"state"`
	// The last short summary of the transcript.
	Summary    string            `json:"summary,omitempty" contract:"maxLength=500"`
	Permission *PermissionPrompt `json:"permission,omitempty"`
	Question   *RunnerQuestion   `json:"question,omitempty"`
	Error      string            `json:"error,omitempty"`
	// Absent: chat.
	View      SessionView `json:"view,omitempty" contract:"ref=daemon.SessionView"`
	StartedAt time.Time   `json:"startedAt"`
	UpdatedAt time.Time   `json:"updatedAt"`
}

// The time spans of the agent sessions. Contract: contract/schema/agent-span.json.

// The kind of the span. Open set. The five counted kinds: model (the wait on the LLM), machine (a program on this
// machine), remote (a wait on another host), you (the agent waits on the user), tool (a tool that the harness runs
// itself). subagent marks the time that a session waits on its subagent (Task or Agent tool, or the task
// notification of a background subagent). It is not agent time: only the spans of the subagent count. A reader
// keeps a value that it does not know and counts it as no kind.
//
//contract:agent-span AgentSpanKind open minLength=1
type SpanKind string

// The five counted kinds, and SpanSubagent: the wait on a subagent, which is not agent time.
const (
	SpanModel    SpanKind = "model"
	SpanMachine  SpanKind = "machine"
	SpanRemote   SpanKind = "remote"
	SpanYou      SpanKind = "you"
	SpanTool     SpanKind = "tool"
	SpanSubagent SpanKind = "subagent"
)

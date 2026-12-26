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

type WorkspaceRef struct {
	Account vendors.AccountID `json:"account"`
	ID      string            `json:"id"`
}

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

// SessionPhase is the state of a DaemonSession. The same values as AgentSession.Phase in the app.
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

// SessionReason tells why a session waits or stopped. ReasonMonitoring: the session works, but only a background shell runs.
type SessionReason string

const (
	ReasonQuestion    SessionReason = "question"
	ReasonPermission  SessionReason = "permission"
	ReasonTurnEnd     SessionReason = "turnEnd"
	ReasonInterrupted SessionReason = "interrupted"
	ReasonError       SessionReason = "error"
	ReasonMonitoring  SessionReason = "monitoring"
)

// SessionView tells how a client shows a session. Open set.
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

// SessionLimit is the usage limit of a session and the plan to resume it. Contract: daemon.json.
type SessionLimit struct {
	Provider string      `json:"provider,omitempty"`
	Code     string      `json:"code,omitempty"`
	Message  string      `json:"message,omitempty"`
	ResetsAt *time.Time  `json:"resetsAt,omitempty"` // absent: the reset time is not known
	Resume   LimitResume `json:"resume"`
	ResumeAt *time.Time  `json:"resumeAt,omitempty"` // only with planned
	InRow    int         `json:"inRow"`
	Cap      int         `json:"cap"`
}

// Values of DaemonSession.Sources.
const (
	SessionSourceHook = "hook"
	SessionSourceOrca = "orca"
	SessionSourceWire = "wire"
)

// DaemonSession is one agent session on the machine, merged from all sources.
type DaemonSession struct {
	ID             string        `json:"id"`
	Machine        string        `json:"machine"`
	Runtime        string        `json:"runtime"`
	Harness        string        `json:"harness"`
	Workspace      string        `json:"workspace,omitempty"`
	Terminal       string        `json:"terminal,omitempty"`
	HarnessSession string        `json:"harnessSession,omitempty"`
	Cwd            string        `json:"cwd"`
	Repo           string        `json:"repo,omitempty"`
	Branch         string        `json:"branch,omitempty"`
	State          SessionPhase  `json:"state"`
	Reason         SessionReason `json:"reason,omitempty"`
	Question       string        `json:"question,omitempty"`
	Prompt         string        `json:"prompt,omitempty"`
	LastMessage    string        `json:"lastMessage,omitempty"`
	StateSince     time.Time     `json:"stateSince"`
	StartedAt      *time.Time    `json:"startedAt,omitempty"` // when the daemon first saw the session; a restart keeps it
	UpdatedAt      time.Time     `json:"updatedAt"`
	Sources        []string      `json:"sources"`
	Key            string        `json:"key,omitempty"`            // the start key of the order that made the session
	Model          string        `json:"model,omitempty"`          // LaunchRequest.Model of the start
	Effort         string        `json:"effort,omitempty"`         // LaunchRequest.Effort of the start
	Profile        string        `json:"profile,omitempty"`        // LaunchRequest.Profile: the OverSire agent name
	View           SessionView   `json:"view,omitempty"`           // empty: chat for the oversire runtime, terminal for the others
	Overseer       string        `json:"overseer,omitempty"`       // LaunchRequest.Overseer of the start
	Account        string        `json:"account,omitempty"`        // the AgentAccount id; empty: not known
	DefinedAccount string        `json:"definedAccount,omitempty"` // LaunchRequest.DefinedAccount of the start
	Auto           *SessionAuto  `json:"auto,omitempty"`           // the auto-approve and Keep going counts; nil: no data
	Limit          *SessionLimit `json:"limit,omitempty"`          // the usage limit and the resume plan; nil: no limit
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

// Event is the hint row of a change of the session on a machine.
func (s DaemonSession) Event(id, machine, action string, at time.Time) vendors.ProviderEvent {
	acct := vendors.AccountID{Provider: s.Runtime, ID: machine}
	ws := s.Workspace
	if ws == "" {
		ws = s.Cwd
	}
	title := s.Repo
	if title == "" && s.Cwd != "" {
		title = filepath.Base(s.Cwd)
	}
	return vendors.ProviderEvent{
		ID: id, Schema: 1, Provider: s.Runtime, Account: acct, Kind: "session", Action: action,
		Subject: SessionSubject(SessionRef{Workspace: WorkspaceRef{Account: acct, ID: ws}, ID: s.ID}),
		At:      at,
		Summary: &vendors.EventSummary{Title: title, Status: string(s.State), Actor: s.Harness},
	}
}

// DaemonSessionsPage is the answer of GET /v1/sessions.
type DaemonSessionsPage struct {
	Sessions []DaemonSession `json:"sessions"`
}

// SessionRow is one row of session.list.
type SessionRow struct {
	Machine   string        `json:"machine"`
	ID        string        `json:"id"`
	Key       string        `json:"key,omitempty"`   // the item
	Kind      string        `json:"kind,omitempty"`  // the start of the session key, for example enhance
	Title     string        `json:"title,omitempty"` // the item title, else the first line of the prompt
	Local     bool          `json:"local"`           // on the machine of the caller
	Agent     string        `json:"agent"`
	Runtime   string        `json:"runtime"`
	Account   string        `json:"account,omitempty"`
	View      SessionView   `json:"view,omitempty"`
	State     string        `json:"state"` // a SessionPhase, or needsInput
	Since     time.Time     `json:"since"`
	Repo      string        `json:"repo,omitempty"`
	Branch    string        `json:"branch,omitempty"`
	Workspace string        `json:"workspace,omitempty"`
	Message   string        `json:"message,omitempty"`
	Auto      *SessionAuto  `json:"auto,omitempty"`
	Limit     *SessionLimit `json:"limit,omitempty"`
}

// SessionAccount is the Claude account of a Claude session.
type SessionAccount struct {
	Session string    `json:"session"`
	Account string    `json:"account"`
	Source  string    `json:"source"`
	At      time.Time `json:"at"`
}

// WaitEnd tells what ended a wait (alerts.json).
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

// SessionSummary is the AI summary of a session, as the machine of the session keeps it.
type SessionSummary struct {
	Done      []string  `json:"done"`
	Files     []string  `json:"files"`
	Decisions []string  `json:"decisions"`
	Questions []string  `json:"questions"`
	At        time.Time `json:"at"`
}

// OfflineMachine is a machine of the group that did not answer.
type OfflineMachine struct {
	Machine  string     `json:"machine"`
	LastSeen *time.Time `json:"lastSeen,omitempty"`
}

// MachineSessions is the data of session.list.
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

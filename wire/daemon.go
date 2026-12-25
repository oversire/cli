package wire

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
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

// Values of DaemonSession.Runtime. Open set.
const (
	RuntimeOrca     = "orca"
	RuntimeOversire = "oversire"
	RuntimeCLI      = "cli"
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

// AgentModel is one model of an agent CLI, as agent-wire ModelInfo or Orca gives it.
type AgentModel struct {
	ID          string   `json:"id"`
	Name        string   `json:"name,omitempty"`
	Description string   `json:"description,omitempty"`
	IsDefault   bool     `json:"isDefault"`
	Efforts     []string `json:"efforts,omitempty"` // the reasoning efforts of the model, as Orca lists them
}

// Values of AgentModels.Source. Open set.
const (
	ModelSourceWire = "wire"
	ModelSourceNone = "none"
	ModelSourceOrca = "orca" // GET /v1/runtimes/{id}/agents/{agent}/models
)

// AgentModels is the answer of GET /v1/agents/{agent}/models and of GET /v1/runtimes/{id}/agents/{agent}/models.
type AgentModels struct {
	Agent  string       `json:"agent"`
	Models []AgentModel `json:"models"`
	Source string       `json:"source"`
	Reason string       `json:"reason,omitempty"` // why the list is empty
}

// RuntimeAgent is an agent kind that a runtime detects and can start, for example opencode in Orca.
type RuntimeAgent struct {
	ID      string `json:"id"`
	Name    string `json:"name"`    // text for the user
	Default bool   `json:"default"` // the runtime marks the kind as its default agent
}

// RuntimeAgentsPage is the answer of GET /v1/runtimes/{id}/agents. An empty list has a reason.
type RuntimeAgentsPage struct {
	Runtime string         `json:"runtime"`
	Agents  []RuntimeAgent `json:"agents"`
	Reason  string         `json:"reason,omitempty"`
}

// Limits of DaemonSession text fields, in characters.
const (
	MaxSessionPrompt      = 2000
	MaxSessionLastMessage = 4000
)

// Clip gives s, or its first n runes when s is longer.
func Clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// ClipWithEllipsis gives s, or its first n-1 runes and "…" when s is longer than n runes. n must be 1 or more.
func ClipWithEllipsis(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// Ref is the runtime reference of the session. The account is the local machine.
func (s DaemonSession) Ref() SessionRef {
	return SessionRef{Workspace: WorkspaceRef{Account: AccountID{Provider: s.Runtime, ID: "local"}, ID: s.Workspace}, ID: s.ID}
}

// Event is the hint row of a change of the session on a machine.
func (s DaemonSession) Event(id, machine, action string, at time.Time) ProviderEvent {
	acct := AccountID{Provider: s.Runtime, ID: machine}
	ws := s.Workspace
	if ws == "" {
		ws = s.Cwd
	}
	title := s.Repo
	if title == "" && s.Cwd != "" {
		title = filepath.Base(s.Cwd)
	}
	return ProviderEvent{
		ID: id, Schema: 1, Provider: s.Runtime, Account: acct, Kind: "session", Action: action,
		Subject: SessionSubject(SessionRef{Workspace: WorkspaceRef{Account: acct, ID: ws}, ID: s.ID}),
		At:      at,
		Summary: &EventSummary{Title: title, Status: string(s.State), Actor: s.Harness},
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

// HookEnv is the environment of the agent process. The oversire hook command sends it with each hook call.
type HookEnv struct {
	PaneKey         string `json:"paneKey,omitempty"`
	TabID           string `json:"tabId,omitempty"`
	WorktreeID      string `json:"worktreeId,omitempty"`
	TerminalHandle  string `json:"terminalHandle,omitempty"`
	WorktreePath    string `json:"worktreePath,omitempty"`
	Pwd             string `json:"pwd,omitempty"`
	PPID            int    `json:"ppid,omitempty"`
	OversireSession string `json:"oversireSession,omitempty"`
}

// HookState is the hook state of a harness. HooksUntrusted: Codex did not approve the hooks yet.
type HookState string

const (
	HooksInstalled   HookState = "installed"
	HooksMissing     HookState = "missing"
	HooksUntrusted   HookState = "untrusted"
	HooksOutdated    HookState = "outdated"
	HooksUnsupported HookState = "unsupported"
)

// HookSettings is the body of GET and PUT /v1/hooks/settings. Loopback only.
type HookSettings struct {
	CIRedirect bool `json:"ciRedirect"`
	// VerifyRedirect is the switch for the refusal of test commands. Nil means not known.
	VerifyRedirect *bool `json:"verifyRedirect,omitempty"`
}

// AppOpenSettings is the body of PUT /v1/app/settings. Loopback only.
// Via names the program that makes the change, for example "cli" or "app@mbp".
type AppOpenSettings struct {
	AutoOpen bool   `json:"autoOpen"`
	Via      string `json:"via,omitempty"`
}

// The values of AppOpenRecord.Result.
const (
	AppOpenOK      = "ok"
	AppOpenTimeout = "timeout"
	AppOpenFailed  = "failed"
)

// AppOpenRecord is the last open of the app by the daemon. The daemon keeps it in memory.
type AppOpenRecord struct {
	At      time.Time `json:"at"`
	Command string    `json:"command,omitempty"`
	Agent   string    `json:"agent,omitempty"`
	Result  string    `json:"result"`
	WaitMs  int       `json:"waitMs,omitempty"`
}

// AppOpenState is the answer of GET /v1/app, PUT /v1/app/settings and POST /v1/app/open. Loopback only.
type AppOpenState struct {
	Connected bool           `json:"connected"`
	CanOpen   bool           `json:"canOpen"`
	AutoOpen  bool           `json:"autoOpen"`
	Opening   bool           `json:"opening"`
	Last      *AppOpenRecord `json:"last,omitempty"`
}

// AppOpenRequest is the body of POST /v1/app/open.
type AppOpenRequest struct {
	Command string `json:"command,omitempty"`
	Agent   string `json:"agent,omitempty"`
}

// HookProblem tells why the hooks of a harness do not work. Open set.
type HookProblem string

const (
	HookExeMissing HookProblem = "exe-missing" // the hooks call a missing binary; Hooks is then outdated
	HookStale      HookProblem = "stale"       // sessions ran, but no hook call came for 15 min
	HookRemoved    HookProblem = "removed"     // the user removed these hooks; the daemon does not install them again
)

// HarnessHooks is the hook state of one harness. Exe is the missing binary with HookExeMissing.
type HarnessHooks struct {
	Name     string      `json:"name"`
	Hooks    HookState   `json:"hooks"`
	Problem  HookProblem `json:"problem,omitempty"`
	Exe      string      `json:"exe,omitempty"`
	LastCall *time.Time  `json:"lastCall,omitempty"`
}

// Values of the roles of a daemon. Open set.
const (
	RoleServe  = "serve"
	RoleRunner = "runner"
)

// DaemonInfo is the answer of GET /v1/whoami on a daemon.
// Device is set only on a call with a credential. Group is empty before the machine has a group.
type DaemonInfo struct {
	Machine   string         `json:"machine"`
	Version   string         `json:"version"`
	Contract  int            `json:"contract"`
	Roles     []string       `json:"roles"`
	Runtimes  []string       `json:"runtimes"`
	Harnesses []HarnessHooks `json:"harnesses"`
	Group     string         `json:"group,omitempty"`
	Home      string         `json:"home,omitempty"`
	Device    string         `json:"device,omitempty"`
	Update    *UpdateStatus  `json:"update,omitempty"`
	Features  []string       `json:"features,omitempty"`
	Listen    DaemonListen   `json:"listen"`
	Alerts    *DaemonAlerts  `json:"alerts,omitempty"`
	Arbor     *ArborInfo     `json:"arbor,omitempty"`
	OS        string         `json:"os,omitempty"` // GOOS
}

// NoWindowsHome is why a Windows machine does not become the home and runs nothing as home.
const NoWindowsHome = "A Windows machine cannot be the home. The home is a macOS or a Linux machine."

// Values of DaemonInfo.Features. Open set.
const (
	FeatureLaunchEnv        = "launch-env"         // LaunchRequest.Env reaches the agent process
	FeatureAgentSecrets     = "agent-secrets"      // the /v1/agent-secrets routes and LaunchRequest.EnvSecrets
	FeatureAppCalls         = "app-calls"          // the /v1/app-calls routes: the oversire commands that the app runs
	FeatureMirror           = "mirror"             // the /v1/mirror routes: the mirror feed for the client apps
	FeatureMemberCalls      = "member-calls"       // the /v1/member-calls routes: the clicks of a client app
	FeatureMirrorCI         = "mirror-ci"          // the mirror kinds ciJobs, ciChecks and ciState, and the query with=ci
	FeatureCIHistory        = "ci-history"         // the mirror kind ciHistory: 35 days of runs with jobs
	FeatureVerifyFindings   = "verify-findings"    // the /v1/verify/findings routes and the frame verifyFinding
	FeatureVerifyFindingsAI = "verify-findings-ai" // POST /v1/verify/findings/ai and GET /v1/verify/note
	FeatureCI               = "ci"                 // the /v1/ci routes: CI reads and wait
	FeatureCIRedirect       = "ci-redirect"        // the /v1/hooks/settings routes: the switch for the CI poll refusal
	FeatureVerify           = "verify"             // the /v1/verify routes and HookSettings.VerifyRedirect
	FeatureCIActions        = "ci-actions"         // the POST /v1/ci write routes: rerun, cancel, dispatch and approve
	FeatureCIStats          = "ci-stats"           // GET /v1/ci/stats and GET /v1/verify/stats
	FeatureLinks            = "links"              // the routes /go/, /v1/presence and /v1/open, and the frame openRoute
	FeatureTestMaps         = "test-maps"          // the /v1/test-maps routes, /v1/verify/settings, /v1/verify/unit-passes and the frame testMap
	FeatureVerifyPlacement  = "verify-placement"   // GET|PUT /v1/verify/placement, VerifyClaimAnswer.Placement and the frame verifyPlacement
	FeatureAppOpen          = "app-open"           // GET /v1/app, PUT /v1/app/settings and POST /v1/app/open (loopback only)
	FeatureVerifyAttest     = "verify-attest"      // CI attestation: /v1/verify/covered, /v1/verify/statuses and the pre-push hook
	FeatureCloudAlerts      = "cloud-alerts"       // POST /v1/alerts/link and DaemonInfo.Alerts
	FeatureAgentAccounts    = "agent-accounts"     // the /v1/agent-accounts routes and oversire limits
	FeatureApprovals        = "approvals"          // the /v1/approvals routes and the check in the hook
	FeatureKeepGoing        = "keep-going"         // KeepGoingPlan, SessionAuto, POST /v1/questions/{id}/hold and PUT /v1/sessions/{id}/keep-going
	FeatureUsage            = "usage"              // the /v1/usage routes: GET /v1/usage, GET and POST /v1/usage/rows
	FeatureAgentDefs        = "agent-defs"         // AgentDef.Account, Mode and Flags, the collection agent-accounts, the /v1/agents and /v1/agent-accounts/{id} routes and LaunchRequest.DefinedAccount
	FeaturePrices           = "prices"             // the collections rate-cards and agent-prices, the /v1/prices routes, /v1/agent-accounts/{id}/price and cost=1 on GET /v1/usage
	FeatureAgentTime        = "agent-time"         // the agent span routes: GET /v1/items/{key}/time and /spans
	FeatureAgentTimeTie     = "agent-time-tie"     // POST /v1/spans/ties and GET /v1/spans/untied
	FeatureCLIClients       = "cli-clients"        // the device kind cli, the loopback routes for a cli credential on Tailscale, POST /v1/group/leave and GET /v1/group?devices=all
	FeatureArtifacts        = "artifacts"          // the /v1/artifacts routes, /a/, /_t/, /h/, /artifacts/ and /bridge
	FeatureArbor            = "arbor"              // DaemonInfo.Arbor and the /v1/arbor routes
	FeatureVendorAccounts   = "vendor-accounts"    // PUT /v1/vendor-accounts (loopback only)
	FeatureVendorData       = "vendor-data"        // the daemon can read the vendors: GET /v1/vendor-data and reads=daemon
	FeatureUsageLimit       = "usage-limit"        // the phase limited, DaemonSession.limit, ?schema=3, POST /v1/sessions/{id}/resume and afterLimit
	FeatureLaunchTabs       = "launch-tabs"        // LaunchRequest.Tab and WorkDir; RunbookStart.Place, Tab and WorkDir
	FeatureActions          = "actions"            // the /v1/actions routes: the table of actions
)

// StateOwner is the answer of GET /v1/state-owner: who has the state of the automatic work.
type StateOwner struct {
	Owner string `json:"owner"`
	Text  string `json:"text,omitempty"`
}

// Values of StateOwner.Owner.
const (
	OwnerDaemon = "daemon"
	OwnerApp    = "app"
	OwnerNone   = "none"
)

// ResumeRequest is the body of POST /v1/sessions/{id}/resume. At absent: now.
type ResumeRequest struct {
	At *time.Time `json:"at,omitempty"`
}

// HookError is the error that a hook reports in StopFailure. Not in the contract.
type HookError struct {
	Type    string `json:"type,omitempty"`
	Message string `json:"message,omitempty"`
	Body    string `json:"body,omitempty"`
	Status  int    `json:"status,omitempty"`
}

// ResumeOrder tells the plugin to send the resume text of a session. Not in the contract.
type ResumeOrder struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionId"`
	Text      string `json:"text"`
	Go        bool   `json:"go"`
	Drop      bool   `json:"drop"`
}

// HookOutput is the hookSpecificOutput of a Claude hook: a UserPromptSubmit that gets more context. Not in the contract.
type HookOutput struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext,omitempty"`
}

// FeedbackOrder tells the OpenCode plugin to prompt a session with a text. Not in the contract.
type FeedbackOrder struct {
	Batch     string `json:"batch"`
	SessionID string `json:"sessionId"`
	Text      string `json:"text"`
}

// HookAnswer is the answer of POST /v1/hooks/{harness}: the OpenCode limit calls, and a text for a Claude or an
// OpenCode session. Not in the contract. An empty answer marshals to {}.
type HookAnswer struct {
	Limited            bool           `json:"limited,omitempty"`
	Resume             *ResumeOrder   `json:"resume,omitempty"`
	Sessions           []string       `json:"sessions,omitempty"`
	Decision           string         `json:"decision,omitempty"`
	Reason             string         `json:"reason,omitempty"`
	HookSpecificOutput *HookOutput    `json:"hookSpecificOutput,omitempty"`
	Feedback           *FeedbackOrder `json:"feedback,omitempty"`
}

// UpdateStatus is the last self-update check of a daemon.
type UpdateStatus struct {
	CheckedAt time.Time `json:"checkedAt"`
	Latest    string    `json:"latest,omitempty"`
	Installed string    `json:"installed,omitempty"` // the daemon restarts with it
	Error     string    `json:"error,omitempty"`
	Fix       string    `json:"fix,omitempty"` // an UpdateFix value
}

// The values of UpdateStatus.Fix. The set is open.
const UpdateFixMove = "move" // the folder of the binary is not writable: move the install to ~/.local/bin

// DaemonListen holds host:port addresses.
type DaemonListen struct {
	Loopback  string `json:"loopback"`
	Tailscale string `json:"tailscale,omitempty"`
	Web       string `json:"web,omitempty"` // the base of the /go/ links
}

// DeviceKind: DeviceDaemon is a machine of the group, DeviceApp an app on a machine without a daemon,
// DeviceCLI an oversire CLI with no daemon on its machine, DeviceWeb a paired browser.
type DeviceKind string

const (
	DeviceDaemon DeviceKind = "daemon"
	DeviceApp    DeviceKind = "app"
	DeviceCLI    DeviceKind = "cli"
	DeviceWeb    DeviceKind = "web"
)

// GroupMember is one machine (daemon) of the group.
type GroupMember struct {
	Machine  string     `json:"machine"`
	Host     string     `json:"host"`
	Addrs    []string   `json:"addrs"`
	Port     int        `json:"port"`
	Roles    []string   `json:"roles"`
	JoinedAt time.Time  `json:"joinedAt"`
	LastSeen *time.Time `json:"lastSeen,omitempty"`
	Version  string     `json:"version,omitempty"` // the CLI version; each member writes its own entry
}

// GroupDevice is one credential holder: a daemon, an app or a CLI.
type GroupDevice struct {
	DeviceID string     `json:"deviceId"`
	Name     string     `json:"name"`
	Kind     DeviceKind `json:"kind"`
	Machine  string     `json:"machine"`
	IssuedBy string     `json:"issuedBy"`
	IssuedAt time.Time  `json:"issuedAt"`
	LastSeen *time.Time `json:"lastSeen,omitempty"` // the last call of the device to this daemon
}

type RemovedMember struct {
	Machine string    `json:"machine"`
	At      time.Time `json:"at"`
}

// GroupCloud is the cloud hub of a group.
type GroupCloud struct {
	Hub     string `json:"hub"`
	Account string `json:"account"`
}

// Group is the "My machines" group. It never holds the secret. Only a JoinResult holds it.
type Group struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Home    string          `json:"home"`
	Version int             `json:"version"`
	Members []GroupMember   `json:"members"`
	Devices []GroupDevice   `json:"devices"`
	Revoked []string        `json:"revoked"`
	Removed []RemovedMember `json:"removed"`
	Cloud   *GroupCloud     `json:"cloud,omitempty"`
	// HomeEpoch increases at each change of the home. A merge takes home and homeEpoch from the side with the higher
	// homeEpoch, so an old home that comes back does not set its stale home again. Absent means 0.
	HomeEpoch int `json:"homeEpoch,omitempty"`
}

// GroupInvite is a join code that a member made.
type GroupInvite struct {
	Code      string    `json:"code"`
	Via       string    `json:"via"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// JoinRequest is the body of POST /v1/group/join and POST /v1/group/requests.
// Code is empty for a request that waits for approval.
type JoinRequest struct {
	Code    string     `json:"code,omitempty"`
	Machine string     `json:"machine"`
	Host    string     `json:"host"`
	Addrs   []string   `json:"addrs,omitempty"`
	Port    int        `json:"port,omitempty"`
	Roles   []string   `json:"roles,omitempty"`
	Kind    DeviceKind `json:"kind"`
	Nonce   string     `json:"nonce"`
}

// JoinPending is a join request that waits for approval. Both sides show Confirm.
type JoinPending struct {
	Request   string    `json:"request"`
	Confirm   string    `json:"confirm"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// DeviceCredential holds a token that is opaque to clients.
type DeviceCredential struct {
	DeviceID string `json:"deviceId"`
	Token    string `json:"token"`
}

// JoinResult is an accepted join. Only a result for DeviceDaemon holds Secret (base64 of 32 bytes).
type JoinResult struct {
	Group      Group            `json:"group"`
	Secret     string           `json:"secret,omitempty"`
	Credential DeviceCredential `json:"credential"`
}

// QuestionVia has the same values as SessionQuestion.Via in the app.
type QuestionVia string

const (
	ViaForm       QuestionVia = "form"
	ViaPermission QuestionVia = "permission"
	ViaTurn       QuestionVia = "turn"
	ViaWaiting    QuestionVia = "waiting"
)

// QuestionSource tells where the items of a question came from.
type QuestionSource string

const (
	SourceHook       QuestionSource = "hook"
	SourceScreen     QuestionSource = "screen"
	SourceTranscript QuestionSource = "transcript"
	SourceMail       QuestionSource = "mail" // an ask of an old Enhance worker; not sent
)

// QuestionApprove is for daemon questions only. Its options are Allow and Deny.
const QuestionApprove QuestionKind = "approve"

// Option labels of a QuestionApprove item.
const (
	OptionAllow = "Allow"
	OptionDeny  = "Deny"
)

// DaemonQuestionItem has the shape of RunnerQuestionItem. Its kind can also be QuestionApprove.
type DaemonQuestionItem RunnerQuestionItem

// DaemonQuestion is one open pause of a session.
type DaemonQuestion struct {
	ID         string               `json:"id"`
	Session    string               `json:"session"`
	Terminal   string               `json:"terminal,omitempty"`
	Harness    string               `json:"harness"`
	Via        QuestionVia          `json:"via"`
	Items      []DaemonQuestionItem `json:"items"`
	Answerable bool                 `json:"answerable"`
	Source     QuestionSource       `json:"source"`
	AskedAt    time.Time            `json:"askedAt"`
	ExpiresAt  *time.Time           `json:"expiresAt,omitempty"`
	KeepGoing  *KeepGoingPlan       `json:"keepGoing,omitempty"` // nil: Keep going is off or has no plan
}

// DaemonQuestionsPage is the answer of GET /v1/questions.
type DaemonQuestionsPage struct {
	Questions []DaemonQuestion `json:"questions"`
}

// States of a QuestionView.
const (
	QuestionOpen     = "open"
	QuestionSending  = "sending"
	QuestionAnswered = "answered"
	QuestionRaced    = "raced" // our answer came after another one
	QuestionGone     = "gone"  // the session ended with no answer
)

// QuestionView is a row of GET /v1/questions?all=1.
type QuestionView struct {
	DaemonQuestion
	State     string `json:"state"`
	Dismissed bool   `json:"dismissed"`
}

// QuestionRowItem is an item of a QuestionRow.
type QuestionRowItem struct {
	ID          string       `json:"id"`
	Text        string       `json:"text"`
	Kind        QuestionKind `json:"kind"`
	Options     []string     `json:"options"`
	AllowsOther bool         `json:"allowsOther"`
	Header      string       `json:"header,omitempty"`
	Why         string       `json:"why,omitempty"`
	Details     []string     `json:"details,omitempty"` // one for each option
}

// QuestionRow is one row of question.list.
type QuestionRow struct {
	ID         string            `json:"id"` // daemon:<machine>:<id on the machine>
	Machine    string            `json:"machine"`
	Session    string            `json:"session"`
	Harness    string            `json:"harness"`
	Key        *string           `json:"key"`
	State      string            `json:"state"`
	Via        QuestionVia       `json:"via"`
	Answerable bool              `json:"answerable"`
	AskedAt    time.Time         `json:"askedAt"`
	ExpiresAt  *time.Time        `json:"expiresAt,omitempty"`
	KeepGoing  *KeepGoingPlan    `json:"keepGoing,omitempty"`
	Items      []QuestionRowItem `json:"items"`
}

// AnswerOutcome is the result of an answer.
type AnswerOutcome string

const (
	AnswerSent            AnswerOutcome = "sent"
	AnswerAlreadyAnswered AnswerOutcome = "alreadyAnswered"
	AnswerGone            AnswerOutcome = "gone"
	AnswerError           AnswerOutcome = "error"
)

// DaemonAnswerResult is the answer of POST /v1/questions/{id}/answer. The body of the call is a QuestionAnswer (RunnerAnswer).
// Code and Message are set with AnswerError.
type DaemonAnswerResult struct {
	Result  AnswerOutcome `json:"result"`
	Code    string        `json:"code,omitempty"`
	Message string        `json:"message,omitempty"`
}

// CodeFormChanged: the form in the terminal changed after the question was read.
const CodeFormChanged = "form_changed"

// Limits and defaults of a SessionAsk and a SessionAskReply, in characters and seconds.
const (
	MaxAskText        = 8000
	MaxAskReply       = 16000
	MaxAskScreenTail  = 8000
	DefaultAskTimeout = 180
	MaxAskTimeout     = 600
)

// AskReadOnlyLine is the line that a read-only ask adds to the text.
const AskReadOnlyLine = "Answer only. Do not change files."

// SessionHandover is the body of POST /v1/sessions/{id}/handover.
type SessionHandover struct {
	View SessionView `json:"view"`
}

// SessionAsk is the body of POST /v1/sessions/{id}/ask.
type SessionAsk struct {
	Text       string `json:"text"`
	TimeoutSec int    `json:"timeoutSec,omitempty"`
	ReadOnly   *bool  `json:"readOnly,omitempty"`
}

// Check fails on an empty or long text and on a negative timeout.
func (a SessionAsk) Check() error {
	n := len([]rune(a.Text))
	switch {
	case strings.TrimSpace(a.Text) == "":
		return errors.New("text is empty")
	case n > MaxAskText:
		return fmt.Errorf("text has %d characters, the limit is %d", n, MaxAskText)
	case a.TimeoutSec < 0:
		return errors.New("timeoutSec is negative")
	}
	return nil
}

// Timeout is TimeoutSec, else the default, at most MaxAskTimeout.
func (a SessionAsk) Timeout() time.Duration {
	sec := a.TimeoutSec
	if sec <= 0 {
		sec = DefaultAskTimeout
	}
	return time.Duration(min(sec, MaxAskTimeout)) * time.Second
}

// Prompt is the text for the agent. Read-only is the default: it adds AskReadOnlyLine.
func (a SessionAsk) Prompt() string {
	if a.ReadOnly != nil && !*a.ReadOnly {
		return a.Text
	}
	return strings.TrimRight(a.Text, "\n") + "\n" + AskReadOnlyLine
}

// Values of SessionAskReply.Error. Open set.
const (
	AskBusy        = "busy"        // 409: a turn is active and the runtime takes no steering
	AskTimeout     = "timeout"     // 504
	AskBadRequest  = "badRequest"  // 400
	AskNoSession   = "noSession"   // 404
	AskUnsupported = "unsupported" // 409: the session has no input path
	AskSendFailed  = "sendFailed"  // 502
	AskGone        = "gone"        // 410: the session went away during the wait
)

// SessionAskReply is the answer of POST /v1/sessions/{id}/ask. 200 has Reply, an error status has Error and Message.
type SessionAskReply struct {
	Reply       string     `json:"reply,omitempty"`
	TurnEndedAt *time.Time `json:"turnEndedAt,omitempty"`
	ScreenTail  string     `json:"screenTail,omitempty"`
	Error       string     `json:"error,omitempty"`
	Message     string     `json:"message,omitempty"`
}

// LeaseRequest is the body of POST /v1/leases/{name} on the home daemon.
type LeaseRequest struct {
	Holder     string `json:"holder"` // the store device id of the app
	HolderName string `json:"holderName"`
	TTLSeconds int    `json:"ttlSeconds"`
	Take       bool   `json:"take,omitempty"` // Ignored by the route. Apps before OVERSIRE-1019 send it.
	// Reads is the query value reads: the strict decode of an old daemon refuses a new body field.
	Reads string `json:"-"`
}

// ReadsDaemon is the Reads of an app that takes the vendor data from the daemon.
const ReadsDaemon = "daemon"

// Limits of LeaseRequest.TTLSeconds.
const (
	LeaseMinTTL = 30
	LeaseMaxTTL = 600
)

// Lease is one named lease: one holder until Until. Epoch increases at each new holder.
type Lease struct {
	Name       string    `json:"name"`
	Holder     string    `json:"holder"`
	HolderName string    `json:"holderName"`
	Epoch      int       `json:"epoch"`
	Until      time.Time `json:"until"`
	Reads      string    `json:"reads,omitempty"` // ReadsDaemon or empty
}

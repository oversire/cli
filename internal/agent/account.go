package agent

import "time"

// The agent accounts of the group and their plan limits. Contract: contract/schema/agent-account.json.

// The agent account limit kinds. Contract: agent-account.json.
const (
	KindLimitsWarned       = "limits.warned"
	KindLimitsReached      = "limits.reached"
	KindLimitsReset        = "limits.reset"
	KindLimitsAcknowledged = "limits.acknowledged"
)

// ZAIPlanPrefix starts the plan name of each z.ai quota read, for example "GLM Coding Max".
const ZAIPlanPrefix = "GLM Coding"

// How the harness logs in. subscription: a plan login. api_key: a saved API key; it gets no limit numbers. token:
// a login token in the env. unknown: the harness does not tell. Open set: a reader keeps a value that it does not
// know.
//
//contract:agent-account
type AgentLogin string

const (
	AgentLoginSubscription AgentLogin = "subscription"
	AgentLoginAPIKey       AgentLogin = "api_key"
	AgentLoginToken        AgentLogin = "token"
	AgentLoginUnknown      AgentLogin = "unknown"
)

// ok: below warnAt. warn: at warnAt or more. high: at highAt or more. reached: at 100%, or the vendor refused a
// call on a limit. unknown: no numbers. The order is unknown, ok, warn, high, reached.
//
//contract:agent-account
type AgentLimitLevel string

const (
	AgentLevelOK      AgentLimitLevel = "ok"
	AgentLevelWarn    AgentLimitLevel = "warn"
	AgentLevelHigh    AgentLimitLevel = "high"
	AgentLevelReached AgentLimitLevel = "reached"
	AgentLevelUnknown AgentLimitLevel = "unknown"
)

// Rank gives the order unknown, ok, warn, high, reached. A value that it does not know is 0.
func (l AgentLimitLevel) Rank() int {
	switch l {
	case AgentLevelOK:
		return 1
	case AgentLevelWarn:
		return 2
	case AgentLevelHigh:
		return 3
	case AgentLevelReached:
		return 4
	}
	return 0
}

// session: a live session sent it. probe: the daemon asked the harness (the visor, or a short child process).
// event: a limits event of the harness, for example a refused call.
//
//contract:agent-account
type AgentAccountSource string

const (
	AgentSourceSession AgentAccountSource = "session"
	AgentSourceProbe   AgentAccountSource = "probe"
	AgentSourceEvent   AgentAccountSource = "event"
)

// Values of AgentAccountOrigin.Kind, and the Home of the user's own login.
const (
	OriginLogin    = "login"
	OriginSecret   = "secret"
	OriginHomeUser = "user"
)

// Where the login is. login: a harness login on one machine; only the daemon of that machine can read it. secret:
// an agent secret on home (daemon.json AgentSecretKey); home can read it.
//
//contract:agent-account
//contract:raw {"oneOf": [{"properties": {"kind": {"const": "login"}}, "required": ["machine", "home"]}, {"properties": {"kind": {"const": "secret"}}, "required": ["scope", "agent", "key"]}]}
type AgentAccountOrigin struct {
	Kind string `json:"kind" contract:"enum=login|secret"`
	// login: the machine of the login.
	Machine string `json:"machine,omitempty" contract:"ref=daemon.MachineName"`
	// login: user (the user's own login of the harness on the machine, as Orca, CLI and shared visor sessions use
	// it), or the name of a visor harness with its own login home.
	Home  string `json:"home,omitempty" contract:"minLength=1 maxLength=200"`
	Scope string `json:"scope,omitempty" contract:"ref=daemon.AgentSecretKey/properties/scope"`
	Agent string `json:"agent,omitempty" contract:"ref=daemon.AgentSecretKey/properties/agent"`
	Key   string `json:"key,omitempty" contract:"ref=daemon.AgentSecretKey/properties/key"`
}

// The use of one plan limit window.
//
//contract:agent-account
type AgentLimitWindow struct {
	Key string `json:"key" contract:"ref=AgentLimitWindowKey"`
	// Narrows the window, for example opus or a Codex limit id.
	Scope string `json:"scope,omitempty" contract:"pattern=^[^/:\\s]{1,64}$"`
	// The window length. 0: not known.
	Minutes     int     `json:"minutes" contract:"minimum=0"`
	UsedPercent float64 `json:"usedPercent" contract:"minimum=0 maximum=100"`
	// An upper bound: the use is below this percent, and usedPercent is 0.
	Below float64 `json:"below,omitempty" contract:"maximum=100 exclusiveMinimum=0"`
	// Absent: not known.
	ResetsAt *time.Time `json:"resetsAt,omitempty"`
	// Home computes it with its levels.
	Level AgentLimitLevel `json:"level"`
	// When the window is full at the current rate, from the use history of the window. Only at warn or higher,
	// when home has enough history.
	FullAt *time.Time `json:"fullAt,omitempty"`
}

// Ref gives the WindowRef: the key, or key/scope.
func (w AgentLimitWindow) Ref() string {
	if w.Scope == "" {
		return w.Key
	}
	return w.Key + "/" + w.Scope
}

//contract:agent-account
type AgentLimits struct {
	// The vendor refused the last call on a limit.
	Rejected bool               `json:"rejected"`
	Windows  []AgentLimitWindow `json:"windows"`
}

// Values of AgentAccountError.Code.
const (
	AccountErrUnsupported = "unsupported"
	AccountErrUnavailable = "unavailable"
	AccountErrFailed      = "failed"
)

// Why the account has no numbers. unsupported: the harness reads no limits. unavailable: this login gets no
// numbers (agent-wire ErrLimitsUnavailable, for example an api_key login). failed: the last read failed.
//
//contract:agent-account
type AgentAccountError struct {
	Code string `json:"code" contract:"enum=unsupported|unavailable|failed"`
	// One line for the user. No secret, no email.
	Message string `json:"message,omitempty" contract:"maxLength=500"`
}

// One agent account, as home merged it.
// Go-only: a writer sets Machines to a non-nil slice.
//
//contract:agent-account
type AgentAccount struct {
	ID string `json:"id" contract:"ref=AgentAccountID"`
	// An agent-wire harness name, for example claude or codex.
	Harness string     `json:"harness" contract:"minLength=1"`
	Login   AgentLogin `json:"login"`
	// The vendor plan name, for example max or plus. Absent: not known.
	Plan    string               `json:"plan,omitempty" contract:"minLength=1 maxLength=80"`
	Origins []AgentAccountOrigin `json:"origins" contract:"minItems=1"`
	// The machines where a daemon saw the account: a login or a session.
	Machines []string `json:"machines" contract:"uniqueItems items.ref=daemon.MachineName"`
	// Absent: no numbers yet.
	Limits *AgentLimits `json:"limits,omitempty"`
	// The worst level of the windows. reached when limits.rejected.
	Level AgentLimitLevel `json:"level"`
	// The last read, good or not.
	ReadAt time.Time          `json:"readAt"`
	Source AgentAccountSource `json:"source"`
	Error  *AgentAccountError `json:"error,omitempty"`
	// The id of the defined account (store.json AgentAccountDef) that this account matches. Absent: no definition
	// links to it.
	Defined string `json:"defined,omitempty" contract:"ref=store.AgentAccountDefID"`
}

// One acknowledge record on home. It holds until the window resets (a new resetsAt), or until the window goes to a
// higher level.
//
//contract:agent-account
type AgentAccountAck struct {
	Account string          `json:"account" contract:"ref=AgentAccountID"`
	Window  string          `json:"window" contract:"ref=WindowRef"`
	Level   AgentLimitLevel `json:"level" contract:"enum=warn|high|reached"`
	// The resetsAt of the window at the acknowledge. Absent: the window gave none.
	ResetsAt *time.Time `json:"resetsAt,omitempty"`
	// Who acknowledged: a human name with no email (git user.name, else the machine name), or the agent
	// harness/session.
	By string    `json:"by" contract:"minLength=1 maxLength=200"`
	At time.Time `json:"at"`
}

// The body of POST /v1/agent-accounts/ack on home. No account: all accounts (Acknowledge all). No window: each
// window of the account at warn or higher. level: the level that the caller showed; home does not acknowledge a
// window that is above it now. undo: remove the matching records.
//
//contract:agent-account
type AgentAccountAckRequest struct {
	Account string          `json:"account,omitempty" contract:"ref=AgentAccountID"`
	Window  string          `json:"window,omitempty" contract:"ref=WindowRef"`
	Level   AgentLimitLevel `json:"level,omitempty" contract:"enum=warn|high|reached"`
	Undo    bool            `json:"undo,omitempty"`
	// The program, for example cli or app@mbp.
	Via string `json:"via,omitempty" contract:"minLength=1"`
	// The agent that acknowledges, for example claude/<session id>, from --harness and --session or the session
	// env. With it, the limits.acknowledged row has the actor type agent.
	Agent string `json:"agent,omitempty" contract:"minLength=1 maxLength=200"`
}

// The answer of POST /v1/agent-accounts/ack: the records that the call added, or removed with undo.
//
//contract:agent-account
type AgentAccountAckResult struct {
	Acks []AgentAccountAck `json:"acks"`
}

// The level settings on home. The defaults: warnAt 70, highAt 90. warnAt is below highAt; home answers 400 when it
// is not. Also the body of PUT /v1/agent-accounts/levels; via only there.
//
//contract:agent-account
type AgentLimitLevels struct {
	WarnAt int    `json:"warnAt" contract:"minimum=1 maximum=98"`
	HighAt int    `json:"highAt" contract:"minimum=2 maximum=99"`
	Via    string `json:"via,omitempty" contract:"minLength=1"`
}

var DefaultAgentLimitLevels = AgentLimitLevels{WarnAt: 70, HighAt: 90} //nolint:gochecknoglobals // the default, no one writes it

// The answer of GET /v1/agent-accounts on home.
//
//contract:agent-account
type AgentAccountsPage struct {
	Accounts []AgentAccount `json:"accounts"`
	// The records that still hold.
	Acks   []AgentAccountAck `json:"acks"`
	Levels AgentLimitLevels  `json:"levels"`
	// The machine that merged the list.
	Home string `json:"home,omitempty" contract:"ref=daemon.MachineName"`
	// The defined accounts, with the agents, the secret keys and the env preview. Absent: home has no feature
	// agent-defs.
	Defined []AgentAccountView `json:"defined,omitempty"`
}

// The body of POST /v1/agent-accounts/report on home (internal, daemon credential). The accounts that one daemon
// read. Home computes level and fullAt again.
//
//contract:agent-account
type AgentAccountReport struct {
	Machine  string         `json:"machine" contract:"ref=daemon.MachineName"`
	Accounts []AgentAccount `json:"accounts" contract:"maxItems=100"`
	At       time.Time      `json:"at"`
}

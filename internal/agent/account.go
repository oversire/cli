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

// AgentLogin tells how the harness logs in. Open set.
type AgentLogin string

const (
	AgentLoginSubscription AgentLogin = "subscription"
	AgentLoginAPIKey       AgentLogin = "api_key"
	AgentLoginToken        AgentLogin = "token"
	AgentLoginUnknown      AgentLogin = "unknown"
)

// AgentLimitLevel is the level of a window or an account.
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

// AgentAccountSource tells what gave the last read.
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

// AgentAccountOrigin is where the login is. login: Machine and Home. secret: Scope, Agent and Key.
type AgentAccountOrigin struct {
	Kind    string `json:"kind"`
	Machine string `json:"machine,omitempty"`
	Home    string `json:"home,omitempty"`
	Scope   string `json:"scope,omitempty"`
	Agent   string `json:"agent,omitempty"`
	Key     string `json:"key,omitempty"`
}

// AgentLimitWindow is the use of one plan limit window.
type AgentLimitWindow struct {
	Key         string          `json:"key"`
	Scope       string          `json:"scope,omitempty"`
	Minutes     int             `json:"minutes"` // 0: not known
	UsedPercent float64         `json:"usedPercent"`
	Below       float64         `json:"below,omitempty"` // an upper bound; UsedPercent is then 0
	ResetsAt    *time.Time      `json:"resetsAt,omitempty"`
	Level       AgentLimitLevel `json:"level"`
	FullAt      *time.Time      `json:"fullAt,omitempty"`
}

// Ref gives the WindowRef: the key, or key/scope.
func (w AgentLimitWindow) Ref() string {
	if w.Scope == "" {
		return w.Key
	}
	return w.Key + "/" + w.Scope
}

type AgentLimits struct {
	Rejected bool               `json:"rejected"` // the vendor refused the last call on a limit
	Windows  []AgentLimitWindow `json:"windows"`
}

// Values of AgentAccountError.Code.
const (
	AccountErrUnsupported = "unsupported"
	AccountErrUnavailable = "unavailable"
	AccountErrFailed      = "failed"
)

// AgentAccountError tells why the account has no numbers.
type AgentAccountError struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// AgentAccount is one agent account, as home merged it. A writer sets Machines to a non-nil slice.
type AgentAccount struct {
	ID       string               `json:"id"`
	Harness  string               `json:"harness"`
	Login    AgentLogin           `json:"login"`
	Plan     string               `json:"plan,omitempty"`
	Origins  []AgentAccountOrigin `json:"origins"`
	Machines []string             `json:"machines"`
	Limits   *AgentLimits         `json:"limits,omitempty"`
	Level    AgentLimitLevel      `json:"level"`
	ReadAt   time.Time            `json:"readAt"`
	Source   AgentAccountSource   `json:"source"`
	Error    *AgentAccountError   `json:"error,omitempty"`
	Defined  string               `json:"defined,omitempty"` // the AgentAccountDef id that this account matches
}

// AgentAccountAck is one acknowledge record on home.
type AgentAccountAck struct {
	Account  string          `json:"account"`
	Window   string          `json:"window"`
	Level    AgentLimitLevel `json:"level"`
	ResetsAt *time.Time      `json:"resetsAt,omitempty"`
	By       string          `json:"by"`
	At       time.Time       `json:"at"`
}

// AgentAccountAckRequest is the body of POST /v1/agent-accounts/ack on home.
type AgentAccountAckRequest struct {
	Account string          `json:"account,omitempty"`
	Window  string          `json:"window,omitempty"`
	Level   AgentLimitLevel `json:"level,omitempty"`
	Undo    bool            `json:"undo,omitempty"`
	Via     string          `json:"via,omitempty"`
	Agent   string          `json:"agent,omitempty"`
}

// AgentAccountAckResult is the answer of POST /v1/agent-accounts/ack.
type AgentAccountAckResult struct {
	Acks []AgentAccountAck `json:"acks"`
}

// AgentLimitLevels are the level settings on home. Via is set only in the PUT body.
type AgentLimitLevels struct {
	WarnAt int    `json:"warnAt"`
	HighAt int    `json:"highAt"`
	Via    string `json:"via,omitempty"`
}

var DefaultAgentLimitLevels = AgentLimitLevels{WarnAt: 70, HighAt: 90} //nolint:gochecknoglobals // the default, no one writes it

// AgentAccountsPage is the answer of GET /v1/agent-accounts on home.
type AgentAccountsPage struct {
	Accounts []AgentAccount     `json:"accounts"`
	Acks     []AgentAccountAck  `json:"acks"`
	Levels   AgentLimitLevels   `json:"levels"`
	Home     string             `json:"home,omitempty"`
	Defined  []AgentAccountView `json:"defined,omitempty"` // empty: home has no feature agent-defs
}

// AgentAccountReport is the body of POST /v1/agent-accounts/report on home: the accounts that one daemon read.
type AgentAccountReport struct {
	Machine  string         `json:"machine"`
	Accounts []AgentAccount `json:"accounts"`
	At       time.Time      `json:"at"`
}

// Package usage holds the token use, the time and the prices of the agent sessions.
package usage

import "time"

// The token use of the agent sessions. Contract: contract/schema/token-usage.json.

// MaxUsageAppend is the most rows in one POST /v1/usage/rows.
const MaxUsageAppend = 500

// The six token kinds. reasoning is a part of output: a reader must not add it to a total. The total is input +
// output + cacheRead + cacheWrite5m + cacheWrite1h.
//
//contract:token-usage
type TokenCounts struct {
	Input        int64 `json:"input" contract:"minimum=0"`
	Output       int64 `json:"output" contract:"minimum=0"`
	CacheRead    int64 `json:"cacheRead" contract:"minimum=0"`
	CacheWrite5m int64 `json:"cacheWrite5m" contract:"minimum=0"`
	CacheWrite1h int64 `json:"cacheWrite1h" contract:"minimum=0"`
	// A part of output.
	Reasoning int64 `json:"reasoning" contract:"minimum=0"`
}

// Total does not add Reasoning: it is in Output already.
func (t TokenCounts) Total() int64 {
	return t.Input + t.Output + t.CacheRead + t.CacheWrite5m + t.CacheWrite1h
}

// Add adds each kind of o to t.
func (t *TokenCounts) Add(o TokenCounts) {
	t.Input += o.Input
	t.Output += o.Output
	t.CacheRead += o.CacheRead
	t.CacheWrite5m += o.CacheWrite5m
	t.CacheWrite1h += o.CacheWrite1h
	t.Reasoning += o.Reasoning
}

// IsZero tells that all six kinds are 0.
func (t TokenCounts) IsZero() bool { return t == TokenCounts{} }

// What the session did. Open set: plan, specCheck, work, review, orchestration (the main session that drives
// subagents), other. A reader keeps a value that it does not know and shows it as other.
//
//contract:token-usage open minLength=1
type UsagePhase string

// The prefix Usage keeps these apart from the SessionPhase names.
const (
	UsagePlan          UsagePhase = "plan"
	UsageSpecCheck     UsagePhase = "specCheck"
	UsageWork          UsagePhase = "work"
	UsageReview        UsagePhase = "review"
	UsageOrchestration UsagePhase = "orchestration"
	UsageOther         UsagePhase = "other"
)

// The usage of one model message. For a harness with no message id: one model of one turn.
//
//contract:token-usage
type TokenUsage struct {
	// <harness>:<message id>. A harness with no message id: <harness>:<harness session>:<seq>:<model>. Codex, omp
	// and OpenCode rows use the message id of the session file. Both OpenCode harnesses use the prefix opencode. A
	// repeat id is not a new row.
	ID string `json:"id" contract:"minLength=1"`
	// The time of the message.
	At      time.Time `json:"at"`
	Machine string    `json:"machine" contract:"ref=daemon.MachineName"`
	// An agent-wire harness name, for example claude or codex. api-key is a call of the API key engine of the
	// daemon.
	Harness string `json:"harness" contract:"minLength=1"`
	Model   string `json:"model" contract:"minLength=1"`
	// The harness session id.
	Session string      `json:"session" contract:"minLength=1"`
	Phase   UsagePhase  `json:"phase"`
	Tokens  TokenCounts `json:"tokens"`
	// cli, orca or oversire. Open set.
	Runtime string `json:"runtime,omitempty" contract:"minLength=1"`
	// The OverSire agent name. Absent: no agent.
	Agent string `json:"agent,omitempty" contract:"minLength=1"`
	// The defined account id: <harness>:<id>, for example claude:btd or codex:personal. Absent: not linked.
	Account string `json:"account,omitempty" contract:"minLength=1"`
	// The AgentAccount id of the limits ledger (agent-account.json).
	ObservedAccount string `json:"observedAccount,omitempty" contract:"ref=agent-account.AgentAccountID"`
	// The agent id of the transcript. For a visor row: the ParentToolUseID.
	Subagent     string `json:"subagent,omitempty" contract:"minLength=1"`
	SubagentType string `json:"subagentType,omitempty" contract:"minLength=1"`
	// The description of the subagent. At most 200 code points. It stays in the group.
	SubagentTask string `json:"subagentTask,omitempty" contract:"minLength=1 maxLength=200"`
	// The session role: new, plan, work, review, refine, enhance or fix. Open set.
	Role       string `json:"role,omitempty" contract:"minLength=1"`
	Item       string `json:"item,omitempty" contract:"minLength=1"`
	ParentItem string `json:"parentItem,omitempty" contract:"minLength=1"`
	Project    string `json:"project,omitempty" contract:"minLength=1"`
	Repo       string `json:"repo,omitempty" contract:"minLength=1"`
	// How the daemon found the item. The same values as the tie of a span.
	Tie SpanTie `json:"tie,omitempty"`
}

// The body of POST /v1/usage/rows.
//
//contract:token-usage
type TokenUsageAppend struct {
	Rows []TokenUsage `json:"rows" contract:"maxItems=500"`
}

// The answer of POST /v1/usage/rows. accepted counts the new rows; a repeat id is not new.
//
//contract:token-usage
type TokenUsageAppendResult struct {
	Accepted int   `json:"accepted" contract:"minimum=0"`
	Head     int64 `json:"head" contract:"minimum=0"`
}

// The answer of GET /v1/usage/rows: the rows for a new home, in order.
//
//contract:token-usage
type TokenUsageRowsPage struct {
	Rows []TokenUsage `json:"rows"`
	// The after value of the next page.
	Next int64 `json:"next" contract:"minimum=0"`
	More bool  `json:"more"`
}

// The total of one group of rows. key has one entry for each dimension of the request (by). The optional cost
// object is on total and on each group, only with cost=1 on a home with the feature prices (prices.json). A new
// optional field keeps the schema number.
//
//contract:token-usage
type TokenUsageGroup struct {
	// Dimension to value. The dimensions: agent, account, item, epic, project, model, phase, session, subagent,
	// scope (main or subagent), harness, machine, day. A row with no value for a dimension has the empty string.
	// The reader shows it as other, or as no agent or unknown.
	Key      map[string]string `json:"key"`
	Tokens   TokenCounts       `json:"tokens"`
	Messages int64             `json:"messages" contract:"minimum=0"`
	First    time.Time         `json:"first"`
	Last     time.Time         `json:"last"`
	Models   []string          `json:"models"`
	// The count of distinct sessions and subagents (session + subagent) in the group.
	Agents int `json:"agents,omitempty" contract:"minimum=0"`
	// Only with the dimension session.
	SubagentType string `json:"subagentType,omitempty"`
	// Only with the dimension session. It never goes to the cloud.
	SubagentTask string `json:"subagentTask,omitempty" contract:"maxLength=200"`
	// Only with the dimension session.
	Phase UsagePhase `json:"phase,omitempty"`
	// Only with cost=1 on a home with the feature prices.
	Cost *UsageCost `json:"cost,omitempty"`
}

// Go-only: TokenUsageTotal is the total of the whole answer.
//
//contract:token-usage
type TokenUsageTotal struct {
	Tokens   TokenCounts `json:"tokens"`
	Messages int64       `json:"messages" contract:"minimum=0"`
	// Only with cost=1 on a home with the feature prices.
	Cost *UsageCost `json:"cost,omitempty"`
}

// The answer of GET /v1/usage. The optional cost object is on total and on each group, only with cost=1 on a home
// with the feature prices (prices.json). A new optional field keeps the schema number.
//
//contract:token-usage
type TokenUsagePage struct {
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	// The time zone of the day dimension, for example Europe/Paris.
	TZ     string            `json:"tz" contract:"minLength=1"`
	By     []string          `json:"by"`
	Total  TokenUsageTotal   `json:"total"`
	Groups []TokenUsageGroup `json:"groups"`
	More   bool              `json:"more"`
}

// UsageQuery is the query of GET /v1/usage. By lists the dimensions: agent, account, item, epic,
// project, model, phase, session, subagent, scope (main or subagent), harness, machine and day.
type UsageQuery struct {
	By                                                                  []string
	Agent, Account, Item, Epic, Project, Model, Phase, Harness, Machine string
	Session, Scope, Day, TZ                                             string
	Tree, Cost                                                          bool
	List                                                                bool // with Cost: the list price, for each account
	Since, Until                                                        time.Time
	Limit                                                               int
}

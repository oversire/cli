// Package usage holds the token use, the time and the prices of the agent sessions.
package usage

import "time"

// The token use of the agent sessions. Contract: contract/schema/token-usage.json.

// MaxUsageAppend is the most rows in one POST /v1/usage/rows.
const MaxUsageAppend = 500

// TokenCounts holds the six token kinds. Reasoning is a part of Output.
type TokenCounts struct {
	Input        int64 `json:"input"`
	Output       int64 `json:"output"`
	CacheRead    int64 `json:"cacheRead"`
	CacheWrite5m int64 `json:"cacheWrite5m"`
	CacheWrite1h int64 `json:"cacheWrite1h"`
	Reasoning    int64 `json:"reasoning"`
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

// UsagePhase tells what the session did. Open set: keep a value that you do not know.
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

// TokenUsage is the usage of one model message. ID is <harness>:<message id>.
type TokenUsage struct {
	ID              string      `json:"id"`
	At              time.Time   `json:"at"`
	Machine         string      `json:"machine"`
	Harness         string      `json:"harness"`
	Model           string      `json:"model"`
	Session         string      `json:"session"` // the harness session id
	Phase           UsagePhase  `json:"phase"`
	Tokens          TokenCounts `json:"tokens"`
	Runtime         string      `json:"runtime,omitempty"`
	Agent           string      `json:"agent,omitempty"`
	Account         string      `json:"account,omitempty"`         // the defined account, <harness>:<id>
	ObservedAccount string      `json:"observedAccount,omitempty"` // the AgentAccount id of the limits ledger
	Subagent        string      `json:"subagent,omitempty"`
	SubagentType    string      `json:"subagentType,omitempty"`
	SubagentTask    string      `json:"subagentTask,omitempty"` // at most 200 code points; stays in the group
	Role            string      `json:"role,omitempty"`
	Item            string      `json:"item,omitempty"`
	ParentItem      string      `json:"parentItem,omitempty"`
	Project         string      `json:"project,omitempty"`
	Repo            string      `json:"repo,omitempty"`
	Tie             SpanTie     `json:"tie,omitempty"`
}

// TokenUsageAppend is the body of POST /v1/usage/rows.
type TokenUsageAppend struct {
	Rows []TokenUsage `json:"rows"`
}

// TokenUsageAppendResult counts the new rows. A repeat id is not new.
type TokenUsageAppendResult struct {
	Accepted int   `json:"accepted"`
	Head     int64 `json:"head"`
}

// TokenUsageRowsPage is the answer of GET /v1/usage/rows.
type TokenUsageRowsPage struct {
	Rows []TokenUsage `json:"rows"`
	Next int64        `json:"next"`
	More bool         `json:"more"`
}

// TokenUsageGroup is the total of one group. Key has one entry for each dimension of the request.
type TokenUsageGroup struct {
	Key          map[string]string `json:"key"`
	Tokens       TokenCounts       `json:"tokens"`
	Messages     int64             `json:"messages"`
	First        time.Time         `json:"first"`
	Last         time.Time         `json:"last"`
	Models       []string          `json:"models"`
	Agents       int               `json:"agents,omitempty"` // distinct sessions and subagents
	SubagentType string            `json:"subagentType,omitempty"`
	SubagentTask string            `json:"subagentTask,omitempty"`
	Phase        UsagePhase        `json:"phase,omitempty"` // only with the dimension session
	Cost         *UsageCost        `json:"cost,omitempty"`  // only with cost=1 on a home with the feature prices
}

// TokenUsageTotal is the total of the whole answer.
type TokenUsageTotal struct {
	Tokens   TokenCounts `json:"tokens"`
	Messages int64       `json:"messages"`
	Cost     *UsageCost  `json:"cost,omitempty"` // only with cost=1 on a home with the feature prices
}

// TokenUsagePage is the answer of GET /v1/usage.
type TokenUsagePage struct {
	Since  time.Time         `json:"since"`
	Until  time.Time         `json:"until"`
	TZ     string            `json:"tz"`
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
	Since, Until                                                        time.Time
	Limit                                                               int
}

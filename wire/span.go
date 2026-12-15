package wire

import "time"

// The time spans of the agent sessions. Contract: contract/schema/agent-span.json.

// MaxSpanAppend is the most rows in one POST /v1/spans/rows.
const MaxSpanAppend = 500

// SpanKind is the kind of a span. Open set: keep a value that you do not know and count it as no kind.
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

// SpanSource tells where a span comes from. Open set.
type SpanSource string

const (
	SpanTranscript SpanSource = "transcript"
	SpanHook       SpanSource = "hook"
	SpanDaemon     SpanSource = "daemon"
)

// SpanTie tells how the daemon found the item of a span or a usage row. Open set: an unknown value is exact.
type SpanTie string

// The exact ties.
const (
	TieTask     SpanTie = "task"
	TiePrompt   SpanTie = "prompt"
	TieLedger   SpanTie = "ledger"
	TieSession  SpanTie = "session"
	TieWorktree SpanTie = "worktree"
)

// The inferred ties. They can change when new signals come.
const (
	TieParent       SpanTie = "parent"
	TieEpic         SpanTie = "epic"
	TieAction       SpanTie = "action"
	TieKeys         SpanTie = "keys"
	TieCreated      SpanTie = "created"
	TieOrchestrator SpanTie = "orchestrator"
	TieCarry        SpanTie = "carry"
)

// TieManual is a tie by the user. It wins over each inferred tie and never changes.
const TieManual SpanTie = "manual"

// Inferred tells if a new signal can change the tie.
func (t SpanTie) Inferred() bool {
	switch t {
	case TieParent, TieEpic, TieAction, TieKeys, TieCreated, TieOrchestrator, TieCarry:
		return true
	}
	return false
}

// Fixed tells if the tie never changes: an exact tie, a manual tie or an unknown value.
func (t SpanTie) Fixed() bool { return t != "" && !t.Inferred() }

// AgentMain is the value of the agent filter for the main session.
// The filter: "" = all agents, AgentMain = the main session, any other value = a subagent id.
const AgentMain = "main"

// AgentTimeSplit holds the milliseconds of each counted kind.
type AgentTimeSplit struct {
	Model   int64 `json:"model"`
	Machine int64 `json:"machine"`
	Remote  int64 `json:"remote"`
	You     int64 `json:"you"`
	Tool    int64 `json:"tool"`
}

// Add adds ms to the field of k. A subagent or an unknown kind adds nothing.
func (t *AgentTimeSplit) Add(k SpanKind, ms int64) {
	switch k {
	case SpanModel:
		t.Model += ms
	case SpanMachine:
		t.Machine += ms
	case SpanRemote:
		t.Remote += ms
	case SpanYou:
		t.You += ms
	case SpanTool:
		t.Tool += ms
	}
}

// Active is the sum of the five kinds.
func (t AgentTimeSplit) Active() int64 { return t.Model + t.Machine + t.Remote + t.You + t.Tool }

func (t AgentTimeSplit) IsZero() bool { return t == AgentTimeSplit{} }

// AgentSpan is one stretch of time of one agent. ID is <origin>:<native id>.
type AgentSpan struct {
	ID           string     `json:"id"`
	Start        time.Time  `json:"start"`
	End          time.Time  `json:"end"`
	Machine      string     `json:"machine"`
	Harness      string     `json:"harness"`
	Session      string     `json:"session"` // the harness session id
	Kind         SpanKind   `json:"kind"`
	Sub          string     `json:"sub,omitempty"`
	Name         string     `json:"name,omitempty"` // the tool name or the command head; at most 80 code points
	Host         string     `json:"host,omitempty"`
	Approx       bool       `json:"approx,omitempty"`
	Source       SpanSource `json:"source"`
	Subagent     string     `json:"subagent,omitempty"`
	SubagentType string     `json:"subagentType,omitempty"`
	Model        string     `json:"model,omitempty"`
	Turn         int        `json:"turn,omitempty"`
	Parent       string     `json:"parent,omitempty"`  // the id of the span that holds this span
	WaitsOn      string     `json:"waitsOn,omitempty"` // the subagent id of a subagent span
	OutputTokens int64      `json:"outputTokens,omitempty"`
	Phase        UsagePhase `json:"phase,omitempty"`
	Runtime      string     `json:"runtime,omitempty"`
	Agent        string     `json:"agent,omitempty"`
	Item         string     `json:"item,omitempty"`
	ParentItem   string     `json:"parentItem,omitempty"`
	Project      string     `json:"project,omitempty"`
	Repo         string     `json:"repo,omitempty"`
	Tie          SpanTie    `json:"tie,omitempty"`
}

// AgentSpanAppend is the body of POST /v1/spans/rows.
type AgentSpanAppend struct {
	Rows []AgentSpan `json:"rows"`
}

// AgentSpanAppendResult counts the new rows. A repeat id is not new.
type AgentSpanAppendResult struct {
	Accepted int   `json:"accepted"`
	Head     int64 `json:"head"`
}

// AgentSpanRowsPage is the answer of GET /v1/spans/rows.
type AgentSpanRowsPage struct {
	Rows []AgentSpan `json:"rows"`
	Next int64       `json:"next"`
	More bool        `json:"more"`
}

// AgentSpanReport is the body of POST /v1/spans: an OverSire command reports its own wait.
type AgentSpanReport struct {
	Harness  string    `json:"harness"`
	Session  string    `json:"session"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Kind     SpanKind  `json:"kind"`
	Sub      string    `json:"sub"`
	Name     string    `json:"name"`
	Host     string    `json:"host,omitempty"`
	Subagent string    `json:"subagent,omitempty"`
}

// AgentSpanPage is the answer of GET /v1/items/{key}/spans: the spans in start order.
type AgentSpanPage struct {
	Spans []AgentSpan `json:"spans"`
	Next  int64       `json:"next"`
	More  bool        `json:"more"`
}

// AgentSpanTieRequest is the body of POST /v1/spans/ties. Item is required unless Untie.
type AgentSpanTieRequest struct {
	Item    string    `json:"item,omitempty"`
	Session string    `json:"session"`         // the harness session id, or a unique prefix of 8 or more characters
	Agent   string    `json:"agent,omitempty"` // AgentMain or a subagent id; "": all agents
	Since   time.Time `json:"since,omitzero"`
	Until   time.Time `json:"until,omitzero"`
	Untie   bool      `json:"untie,omitempty"`
}

// AgentSpanTieResult is the answer of POST /v1/spans/ties: the count of the rows that changed.
type AgentSpanTieResult struct {
	Item    string `json:"item,omitempty"`
	Session string `json:"session"` // the full harness session id
	Spans   int    `json:"spans"`
	Usage   int    `json:"usage"`
}

// AgentUntiedSession is the untied time of one session.
type AgentUntiedSession struct {
	Session  string         `json:"session"`
	Harness  string         `json:"harness"`
	Machine  string         `json:"machine"`
	Repo     string         `json:"repo,omitempty"`
	Agents   int            `json:"agents"`
	Spans    int            `json:"spans"`
	First    time.Time      `json:"first"`
	Last     time.Time      `json:"last"`
	ActiveMs int64          `json:"activeMs"`
	Time     AgentTimeSplit `json:"time"`
}

// MaxUntiedSessions is the most sessions in one AgentUntiedPage.
const MaxUntiedSessions = 200

// AgentUntiedPage is the answer of GET /v1/spans/untied, the largest first.
// ActiveMs counts all sessions that agree with the query, also the sessions after the limit.
type AgentUntiedPage struct {
	Sessions []AgentUntiedSession `json:"sessions"`
	ActiveMs int64                `json:"activeMs"`
}

// AgentWaitStats holds the waits of one kind and one sub-kind.
type AgentWaitStats struct {
	Count       int    `json:"count"`
	TotalMs     int64  `json:"totalMs"`
	MedianMs    int64  `json:"medianMs"`
	LongestMs   int64  `json:"longestMs"`
	LongestName string `json:"longestName,omitempty"`
}

// AgentTimePhase is the time of one phase.
type AgentTimePhase struct {
	Phase UsagePhase     `json:"phase"`
	Time  AgentTimeSplit `json:"time"`
}

// AgentTimeItem is the time of one item. Item "" holds the spans with no item.
type AgentTimeItem struct {
	Item     string         `json:"item"`
	Time     AgentTimeSplit `json:"time"`
	ActiveMs int64          `json:"activeMs"`
	OpenMs   int64          `json:"openMs"`
	First    time.Time      `json:"first,omitzero"`
	Last     time.Time      `json:"last,omitzero"`
	Tie      SpanTie        `json:"tie,omitempty"`
	WallMs   int64          `json:"wallMs,omitempty"`  // only with the wall time
	AloneMs  int64          `json:"aloneMs,omitempty"` // only with the wall time
}

// AgentTimeAgent is one lane: the main session or a subagent.
type AgentTimeAgent struct {
	Session      string         `json:"session"`
	Subagent     string         `json:"subagent,omitempty"`
	SubagentType string         `json:"subagentType,omitempty"`
	Model        string         `json:"model,omitempty"`
	Item         string         `json:"item,omitempty"`
	Phase        UsagePhase     `json:"phase"`
	Time         AgentTimeSplit `json:"time"`
	First        time.Time      `json:"first"`
	Last         time.Time      `json:"last"`
	Spans        int            `json:"spans"` // the subagent spans too
}

// AgentTimeSub is one row of Machine by command or Remote by source.
type AgentTimeSub struct {
	Sub  string `json:"sub"`
	Host string `json:"host,omitempty"`
	Ms   int64  `json:"ms"`
}

// AgentTimeWaits holds the waits on you. Reviews is nil with no remote/review span.
type AgentTimeWaits struct {
	Approvals AgentWaitStats  `json:"approvals"`
	Questions AgentWaitStats  `json:"questions"`
	Reviews   *AgentWaitStats `json:"reviews,omitempty"`
}

// AgentAtWork is a stretch of the wall time with the same count of agents at work.
type AgentAtWork struct {
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Agents  int       `json:"agents"`
	Blocked bool      `json:"blocked"`
}

// AgentTimeWall is the wall clock: each millisecond counts once.
type AgentTimeWall struct {
	WallMs    int64          `json:"wallMs"`
	AgentMs   int64          `json:"agentMs"`
	Parallel  float64        `json:"parallel"`
	BlockedMs int64          `json:"blockedMs"`
	IdleMs    int64          `json:"idleMs"`
	Time      AgentTimeSplit `json:"time"`
	AtWork    []AgentAtWork  `json:"atWork"`
}

// AgentTimePage is the answer of GET /v1/items/{key}/time.
type AgentTimePage struct {
	Key      string           `json:"key"`
	Total    AgentTimeSplit   `json:"total"`
	ActiveMs int64            `json:"activeMs"`
	IdleMs   int64            `json:"idleMs"`
	OpenMs   int64            `json:"openMs"`
	First    time.Time        `json:"first,omitzero"`
	Last     time.Time        `json:"last,omitzero"`
	ApproxMs int64            `json:"approxMs,omitempty"`
	Phases   []AgentTimePhase `json:"phases"`
	Items    []AgentTimeItem  `json:"items"`
	Agents   []AgentTimeAgent `json:"agents"`
	Machine  []AgentTimeSub   `json:"machine"`
	Remote   []AgentTimeSub   `json:"remote"`
	Longest  []AgentSpan      `json:"longest"`
	Waits    AgentTimeWaits   `json:"waits"`
	Wall     *AgentTimeWall   `json:"wall,omitempty"` // only with the wall time
}

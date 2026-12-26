package usage

import (
	"time"

	"github.com/oversire/cli/internal/session"
)

// The time spans of the agent sessions. Contract: contract/schema/agent-span.json.

// MaxSpanAppend is the most rows in one POST /v1/spans/rows.
const MaxSpanAppend = 500

// SpanKind is in internal/session.
type SpanKind = session.SpanKind

const (
	SpanModel    = session.SpanModel
	SpanMachine  = session.SpanMachine
	SpanRemote   = session.SpanRemote
	SpanYou      = session.SpanYou
	SpanTool     = session.SpanTool
	SpanSubagent = session.SpanSubagent
)

// Where the span comes from: transcript, hook or daemon. transcript is a vendor session file (Claude transcript,
// Codex rollout, omp session file, OpenCode database). Open set.
//
//contract:agent-span AgentSpanSource open minLength=1
type SpanSource string

const (
	SpanTranscript SpanSource = "transcript"
	SpanHook       SpanSource = "hook"
	SpanDaemon     SpanSource = "daemon"
)

// How the daemon found the item. Exact: task, prompt, ledger, session, worktree. Inferred: parent, epic, action,
// keys, created, orchestrator, carry. Manual: manual (a user tie). Inferred ties can change when new signals come.
// Exact and manual ties never change. Open set: a reader treats a value that it does not know as exact.
//
//contract:agent-span AgentSpanTie open minLength=1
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

// AgentMain is in internal/session.
const AgentMain = session.AgentMain

// Milliseconds for each counted kind. A subagent span adds to no field.
//
//contract:agent-span
type AgentTimeSplit struct {
	Model   int64 `json:"model" contract:"minimum=0"`
	Machine int64 `json:"machine" contract:"minimum=0"`
	Remote  int64 `json:"remote" contract:"minimum=0"`
	You     int64 `json:"you" contract:"minimum=0"`
	Tool    int64 `json:"tool" contract:"minimum=0"`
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

// One stretch of time of one agent. A span inside another span of the same agent takes that time from it.
//
//contract:agent-span
type AgentSpan struct {
	// <origin>:<native id>. claude: a Claude transcript span, codex, omp, opencode: a span of a vendor session
	// file (both OpenCode harnesses use opencode), hook: a hook span, cmd: a command report, visor: a visor span.
	// A repeat id is not a new row.
	ID    string    `json:"id" contract:"pattern=^[a-z]+:\\S+$"`
	Start time.Time `json:"start"`
	// Not before start.
	End     time.Time `json:"end"`
	Machine string    `json:"machine" contract:"ref=daemon.MachineName"`
	// An agent-wire harness name, for example claude or codex.
	Harness string `json:"harness" contract:"minLength=1"`
	// The harness session id.
	Session string   `json:"session" contract:"minLength=1"`
	Kind    SpanKind `json:"kind"`
	Sub     string   `json:"sub,omitempty" contract:"ref=AgentSpanSub"`
	// The tool name. For a shell command: the command head, never the arguments. At most 80 code points. The
	// daemon clears it after 90 days.
	Name string `json:"name,omitempty" contract:"minLength=1 maxLength=80"`
	// The other machine of a remote span, when known.
	Host string `json:"host,omitempty" contract:"minLength=1"`
	// True when the end of a you span is not the time of the decision: the span ends at the tool result or the
	// refusal and includes the run of the tool. Absent: false.
	Approx bool       `json:"approx,omitempty"`
	Source SpanSource `json:"source"`
	// The agent id of the subagent. Absent: the main session.
	Subagent     string `json:"subagent,omitempty" contract:"minLength=1"`
	SubagentType string `json:"subagentType,omitempty" contract:"minLength=1"`
	Model        string `json:"model,omitempty" contract:"minLength=1"`
	// The prompt count of its transcript. 1 for the first prompt.
	Turn int `json:"turn,omitempty" contract:"minimum=1"`
	// The id of the span that holds this span.
	Parent string `json:"parent,omitempty" contract:"minLength=1"`
	// The subagent id of a subagent span.
	WaitsOn string `json:"waitsOn,omitempty" contract:"minLength=1"`
	// The output tokens of a model span.
	OutputTokens int64      `json:"outputTokens,omitempty" contract:"minimum=0"`
	Phase        UsagePhase `json:"phase,omitempty"`
	// cli, orca or oversire. Open set.
	Runtime string `json:"runtime,omitempty" contract:"minLength=1"`
	// The OverSire agent name.
	Agent      string  `json:"agent,omitempty" contract:"minLength=1"`
	Item       string  `json:"item,omitempty" contract:"minLength=1"`
	ParentItem string  `json:"parentItem,omitempty" contract:"minLength=1"`
	Project    string  `json:"project,omitempty" contract:"minLength=1"`
	Repo       string  `json:"repo,omitempty" contract:"minLength=1"`
	Tie        SpanTie `json:"tie,omitempty"`
}

// The body of POST /v1/spans/rows.
//
//contract:agent-span
type AgentSpanAppend struct {
	Rows []AgentSpan `json:"rows" contract:"maxItems=500"`
}

// The answer of POST /v1/spans/rows. accepted counts the new rows; a repeat id is not new.
//
//contract:agent-span
type AgentSpanAppendResult struct {
	Accepted int   `json:"accepted" contract:"minimum=0"`
	Head     int64 `json:"head" contract:"minimum=0"`
}

// The answer of GET /v1/spans/rows: the rows for a new home, in order.
//
//contract:agent-span
type AgentSpanRowsPage struct {
	Rows []AgentSpan `json:"rows"`
	// The after value of the next page.
	Next int64 `json:"next" contract:"minimum=0"`
	More bool  `json:"more"`
}

// The body of POST /v1/spans: an OverSire command reports its own wait. The daemon writes a child span inside the
// shell span of the command. The route refuses an empty name.
//
//contract:agent-span
type AgentSpanReport struct {
	Harness string `json:"harness" contract:"minLength=1"`
	// The harness session id.
	Session string    `json:"session" contract:"minLength=1"`
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Kind    SpanKind  `json:"kind"`
	Sub     string    `json:"sub" contract:"ref=AgentSpanSub"`
	// The command head, for example oversire ci wait.
	Name     string `json:"name" contract:"minLength=1 maxLength=80"`
	Host     string `json:"host,omitempty" contract:"minLength=1"`
	Subagent string `json:"subagent,omitempty" contract:"minLength=1"`
}

// The answer of GET /v1/items/{key}/spans: the spans in start order. The agent filter: absent or empty = all
// agents, main = the main session, any other value = a subagent id.
//
//contract:agent-span
type AgentSpanPage struct {
	Spans []AgentSpan `json:"spans"`
	// The after value of the next page.
	Next int64 `json:"next" contract:"minimum=0"`
	More bool  `json:"more"`
}

// The body of POST /v1/spans/ties: the user ties the spans and the usage rows of a session to an item, or unties
// them. A manual tie wins over each inferred tie and never changes an exact tie. item is required when untie is
// absent.
//
//contract:agent-span
type AgentSpanTieRequest struct {
	Item string `json:"item,omitempty" contract:"ref=event.Key"`
	// The harness session id, or a unique prefix of it.
	Session string `json:"session" contract:"minLength=8"` // the harness session id, or a unique prefix of 8 or more characters
	// main (the main session) or a subagent id. Absent: all agents.
	Agent string `json:"agent,omitempty" contract:"minLength=1"`
	// Absent: the first span of the session.
	Since time.Time `json:"since,omitzero"`
	// Absent: the last span of the session. After since.
	Until time.Time `json:"until,omitzero"`
	// True: remove the manual tie of the window. Absent: false.
	Untie bool `json:"untie,omitempty"`
}

// The answer of POST /v1/spans/ties. spans and usage count the rows of the window that the request changed.
//
//contract:agent-span
type AgentSpanTieResult struct {
	// The item of the tie. For an untie: the item that the untie removed, when known.
	Item string `json:"item,omitempty" contract:"minLength=1"`
	// The full harness session id.
	Session string `json:"session" contract:"minLength=1"`
	Spans   int    `json:"spans" contract:"minimum=0"`
	Usage   int    `json:"usage" contract:"minimum=0"`
}

// The untied time of one session: the spans with no item. A subagent span adds no time.
//
//contract:agent-span
type AgentUntiedSession struct {
	// The harness session id.
	Session string `json:"session" contract:"minLength=1"`
	Harness string `json:"harness" contract:"minLength=1"`
	Machine string `json:"machine" contract:"ref=daemon.MachineName"`
	Repo    string `json:"repo,omitempty" contract:"minLength=1"`
	// The count of the agents with untied spans: the main session and each subagent.
	Agents int `json:"agents" contract:"minimum=0"`
	// The count of the untied spans.
	Spans int       `json:"spans" contract:"minimum=0"`
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
	// The union of the untied spans of each agent, added over the agents.
	ActiveMs int64          `json:"activeMs" contract:"minimum=0"`
	Time     AgentTimeSplit `json:"time"`
}

// MaxUntiedSessions is the most sessions in one AgentUntiedPage.
const MaxUntiedSessions = 200

// The answer of GET /v1/spans/untied: the sessions with the most untied time, the largest first.
//
//contract:agent-span
type AgentUntiedPage struct {
	Sessions []AgentUntiedSession `json:"sessions" contract:"maxItems=200"`
	// The untied time of all the sessions that agree with the query, also the sessions after the limit.
	ActiveMs int64 `json:"activeMs" contract:"minimum=0"`
}

// The waits of one kind and one sub-kind, by the length of each span. medianMs: the middle value; with an even
// count, the mean of the two middle values, rounded down. All 0 with no span.
//
//contract:agent-span
type AgentWaitStats struct {
	Count     int   `json:"count" contract:"minimum=0"`
	TotalMs   int64 `json:"totalMs" contract:"minimum=0"`
	MedianMs  int64 `json:"medianMs" contract:"minimum=0"`
	LongestMs int64 `json:"longestMs" contract:"minimum=0"`
	// The name of the longest span.
	LongestName string `json:"longestName,omitempty" contract:"minLength=1"`
}

// The time of one phase. A phase with no time has no row. Order: orchestration, plan, specCheck, work, review,
// other, then other values by name.
//
//contract:agent-span
type AgentTimePhase struct {
	Phase UsagePhase     `json:"phase"`
	Time  AgentTimeSplit `json:"time"`
}

// The time of one item. Order: by first, the row "" last.
//
//contract:agent-span
type AgentTimeItem struct {
	// The item key. "": not tied.
	Item string         `json:"item"`
	Time AgentTimeSplit `json:"time"`
	// The union of the spans of the item over all agents: each millisecond once.
	ActiveMs int64 `json:"activeMs" contract:"minimum=0"`
	// last - first.
	OpenMs int64     `json:"openMs" contract:"minimum=0"`
	First  time.Time `json:"first,omitzero"`
	Last   time.Time `json:"last,omitzero"`
	// The tie with the most time in the row.
	Tie SpanTie `json:"tie,omitempty"`
	// Only with the wall time: the share of the wall time.
	WallMs int64 `json:"wallMs,omitempty" contract:"minimum=0"`
	// Only with the wall time: the time when no other agent was at work.
	AloneMs int64 `json:"aloneMs,omitempty" contract:"minimum=0"`
}

// One lane for each agent: the main session or a subagent. Order: by first.
//
//contract:agent-span
type AgentTimeAgent struct {
	Session string `json:"session" contract:"minLength=1"`
	// Absent: the main session.
	Subagent     string         `json:"subagent,omitempty" contract:"minLength=1"`
	SubagentType string         `json:"subagentType,omitempty" contract:"minLength=1"`
	Model        string         `json:"model,omitempty" contract:"minLength=1"`
	Item         string         `json:"item,omitempty" contract:"minLength=1"`
	Phase        UsagePhase     `json:"phase"`
	Time         AgentTimeSplit `json:"time"`
	First        time.Time      `json:"first"`
	Last         time.Time      `json:"last"`
	// The count of the spans of the lane, the subagent spans too.
	Spans int `json:"spans" contract:"minimum=0"`
}

// One row of Machine by command or Remote by source. Order: ms, the longest first.
//
//contract:agent-span
type AgentTimeSub struct {
	Sub  string `json:"sub" contract:"ref=AgentSpanSub"`
	Host string `json:"host,omitempty" contract:"minLength=1"`
	Ms   int64  `json:"ms" contract:"minimum=0"`
}

// The waits on you. reviews: absent with no remote/review span.
//
//contract:agent-span
type AgentTimeWaits struct {
	Approvals AgentWaitStats  `json:"approvals"`
	Questions AgentWaitStats  `json:"questions"`
	Reviews   *AgentWaitStats `json:"reviews,omitempty"`
}

// A stretch of the wall time with the same count of agents at work. blocked: each agent at work waits on you.
//
//contract:agent-span
type AgentAtWork struct {
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Agents  int       `json:"agents" contract:"minimum=0"`
	Blocked bool      `json:"blocked"`
}

// The wall clock: each millisecond counts once. When n agents are at work, each gets 1/n of it. parallel = agentMs
// / wallMs (0 when wallMs is 0).
//
//contract:agent-span
type AgentTimeWall struct {
	// The time with at least one agent at work.
	WallMs    int64   `json:"wallMs" contract:"minimum=0"`
	AgentMs   int64   `json:"agentMs" contract:"minimum=0"`
	Parallel  float64 `json:"parallel" contract:"minimum=0"`
	BlockedMs int64   `json:"blockedMs" contract:"minimum=0"`
	// The open range less wallMs.
	IdleMs int64 `json:"idleMs" contract:"minimum=0"`
	// The wall time by kind. The sum is wallMs.
	Time AgentTimeSplit `json:"time"`
	// From first to last, in order. A stretch with no agent has agents 0.
	AtWork []AgentAtWork `json:"atWork"`
}

// The answer of GET /v1/items/{key}/time. The query: tree (the sub-items too), wall (the wall time), agent (absent
// or empty = all agents, main = the main session, any other value = a subagent id), since and until.
//
//contract:agent-span
type AgentTimePage struct {
	Key   string         `json:"key" contract:"minLength=1"`
	Total AgentTimeSplit `json:"total"`
	// The union of the lanes: each millisecond once.
	ActiveMs int64 `json:"activeMs" contract:"minimum=0"`
	// openMs - activeMs.
	IdleMs int64 `json:"idleMs" contract:"minimum=0"`
	// last - first.
	OpenMs int64     `json:"openMs" contract:"minimum=0"`
	First  time.Time `json:"first,omitzero"`
	Last   time.Time `json:"last,omitzero"`
	// The part of total.you that comes from spans with approx. Absent: 0.
	ApproxMs int64            `json:"approxMs,omitempty" contract:"minimum=0"`
	Phases   []AgentTimePhase `json:"phases"`
	// Without tree: one row for the key.
	Items   []AgentTimeItem  `json:"items"`
	Agents  []AgentTimeAgent `json:"agents"`
	Machine []AgentTimeSub   `json:"machine"`
	Remote  []AgentTimeSub   `json:"remote"`
	// The longest spans that hold no other span, the longest first. No subagent span.
	Longest []AgentSpan    `json:"longest" contract:"maxItems=10"`
	Waits   AgentTimeWaits `json:"waits"`
	// Only with wall.
	Wall *AgentTimeWall `json:"wall,omitempty"`
}

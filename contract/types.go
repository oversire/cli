package contract

import "time"

// Go-only: the definitions of the contract that no Go type of a module has. TestSchemas reads them. Most of them are
// values or messages of the cloud.

// The raw value of RunStatus: queued, in_progress or completed. A vendor state that the adapter does not map
// passes through.
//
//contract:ci CIRunStatus
type CIRunStatus string

// A UTC day, YYYY-MM-DD.
//
//contract:ci-stats Day pattern=^[0-9]{4}-[0-9]{2}-[0-9]{2}$
type StatsDay string

//contract:prices Day format=date pattern=^\d{4}-\d{2}-\d{2}$
type PriceDay string

// The ISO week of the run, for example 2026-W50.
//
//contract:verify-findings-ai Week pattern=^[0-9]{4}-W[0-9]{2}$
type Week string

// r- and the short id of the epic or the key of the parent in lower case, for example r-4a44bd or r-oversire-1097.
// A next run of the same scope adds a suffix.
//
//contract:conduct RunID pattern=^r-[a-z0-9-]{1,60}$
type ConductRunID string

//contract:runbook RunID pattern=^rb_[0-9a-f]{8}$
type RunbookRunID string

// Unique in a runbook. Lowercase.
//
//contract:runbook StepID pattern=^[a-z0-9-]+$ minLength=1 maxLength=40
type StepID string

// The name of a repo of the workspace: its folder name, for example oversire.
//
//contract:conduct Repo pattern=^[a-z0-9][a-z0-9._-]*$ maxLength=60
type Repo string

// An absolute path on the machine of the run.
//
//contract:conduct Path minLength=1 maxLength=1024
type Path string

// A git commit, abbreviated or full.
//
//contract:conduct Sha pattern=^[0-9a-f]{7,40}$
type Sha string

// Repo to commit.
//
//contract:conduct Shas
type Shas map[string]Sha

// The name of an agent harness, for example claude, codex or opencode. Open set.
//
//contract:conduct Harness pattern=^[a-z0-9][a-z0-9-]*$
type Harness string

// Opaque and stable. The agent-wire Account.ID: a hash of the vendor account id, never the email. A token or key:
// the agentwire.TokenAccount hash of the value (domain-separated SHA-256), made by home at set time and by visor
// at session start, so both give the same id.
//
//contract:agent-account AgentAccountID pattern=^[A-Za-z0-9._-]{1,128}$
type AgentAccountID string

// The agent-wire window key, from the window length. Open set.
//
//contract:agent-account AgentLimitWindowKey enum=five_hour|daily|weekly|monthly|custom
type AgentLimitWindowKey string

// One window of an account: the key, or key/scope when the window has a scope, for example weekly/opus.
//
//contract:agent-account WindowRef pattern=^[a-z_]+(/[^/:\s]{1,64})?$
type WindowRef string

// The op and its payload. A WorkOrder and a WorkOrderDraft hold these two fields at their top level.
//
//contract:work-order
//contract:raw {"oneOf": [
//contract:raw {"type": "object", "properties": {"op": {"const": "sessionStart"}, "payload": {"$ref": "actions.json#/$defs/LaunchRequest"}}, "required": ["op", "payload"]},
//contract:raw {"type": "object", "properties": {"op": {"const": "sessionStop"}, "payload": {"$ref": "#/$defs/SessionPayload"}}, "required": ["op", "payload"]},
//contract:raw {"type": "object", "properties": {"op": {"const": "sessionRead"}, "payload": {"$ref": "#/$defs/ReadPayload"}}, "required": ["op", "payload"]},
//contract:raw {"type": "object", "properties": {"op": {"const": "sessionSend"}, "payload": {"$ref": "#/$defs/SendPayload"}}, "required": ["op", "payload"]},
//contract:raw {"type": "object", "properties": {"op": {"const": "sessionHistory"}, "payload": {"$ref": "#/$defs/HistoryPayload"}}, "required": ["op", "payload"]}]}
type SessionOrder any

// The proposal of a suggestion. On accept, the hub makes a WorkOrder from it.
//
//contract:work-order
//contract:raw {"allOf": [{"$ref": "#/$defs/SessionOrder"}]}
type WorkOrderDraft struct {
	// The AgentRuntime provider id, for example orca or oversire.
	Runtime string `json:"runtime" contract:"ref=refs.ProviderID"`
	// The runner device. Missing: the hub picks a runner with the runtime.
	Runner string `json:"runner,omitempty"`
	Op     string `json:"op" contract:"enum=sessionStart|sessionStop|sessionRead|sessionSend|sessionHistory"`
	// Go-only: the payload of the op.
	Payload any `json:"payload" contract:"type=object"`
}

// Collection runners, one record for each runner device (id = device). Only the hub writes it, on each hello and
// close.
//
//contract:runner
type RunnerState struct {
	Device   string   `json:"device" contract:"minLength=1"`
	Version  string   `json:"version"`
	Contract int      `json:"contract"`
	Runtimes []string `json:"runtimes" contract:"items.ref=refs.ProviderID"`
	OS       string   `json:"os,omitempty"`
	// Go-only: orders.AllowSummary.
	Allow  any  `json:"allow,omitempty" contract:"ref=AllowSummary"`
	Online bool `json:"online"`
	// The last hello or close.
	LastSeen time.Time `json:"lastSeen" contract:"format=date-time"`
}

//contract:runner
//contract:union internal/flow/orders Hello Ack Result Session Paths Welcome Refused Order Update
type RunnerMessage any

// A JSON frame from the client to the daemon.
//
//contract:session-stream
//contract:union internal/session StreamAttach StreamAck StreamControl StreamRelease StreamSend StreamInterrupt
type StreamClientFrame any

// A JSON frame from the daemon to the client.
//
//contract:session-stream
//contract:union internal/session StreamAttached StreamResized StreamLease StreamTurns StreamEnded StreamError
type StreamDaemonFrame any

// The sub-kind. Open set. model: response. machine: test, build, git, queue, background, other. remote: ci,
// verify, git, gh, http, ssh, deps, web, mcp, tracker, review. you: approval, question, plan. tool: read, edit,
// search, mcp, other. An exec tool is machine/other.
//
//contract:agent-span AgentSpanSub minLength=1
type AgentSpanSub string

// A time with milliseconds, for example 2026-12-13T19:31:05.874Z.
//
//contract:agent-span Date format=date-time
type SpanDate string

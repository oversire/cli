package app

import (
	"encoding/json"
	"fmt"
	"strings"
)

// AgentHeader marks a call of an AI agent. The CLI sets it from the env of the agent session; the value names the agent.
const AgentHeader = "X-OverSire-Agent"

// MaxCallBody is the largest body of a call and of its answer.
const MaxCallBody = 16 << 20

// One entry of the table of actions. command holds the command words, for example item status. humanOnly: each
// agent is refused. homeOnly: only from the home machine. appOnly: why only a page runs it.
//
//contract:app-call
type ActionInfo struct {
	ID        string      `json:"id" contract:"minLength=1"`
	Title     string      `json:"title" contract:"minLength=1"`
	Help      string      `json:"help" contract:"minLength=1"`
	Kind      ActionKind  `json:"kind"`
	Command   string      `json:"command,omitempty" contract:"minLength=1"`
	Args      []ActionArg `json:"args"`
	HumanOnly bool        `json:"humanOnly,omitempty"`
	HomeOnly  bool        `json:"homeOnly,omitempty"`
	AppOnly   string      `json:"appOnly,omitempty" contract:"minLength=1"`
}

// Text gives the text of one operation for an LLM: the help and MCP show it.
func (a ActionInfo) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s", a.ID, a.Kind)
	if a.Command != "" {
		b.WriteString("  oversire " + a.Command)
	}
	b.WriteString("\n  " + a.Help)
	argText(&b, a.Args, "  ")
	if a.HumanOnly {
		b.WriteString("\n  Only a person runs it.")
	}
	if a.HomeOnly {
		b.WriteString("\n  Runs only on the home machine.")
	}
	return b.String()
}

// argText writes one line for each arg, in columns. The fields of an object follow with more indent.
func argText(b *strings.Builder, args []ActionArg, indent string) {
	types := make([]string, len(args))
	names, width := 0, 0
	for i, a := range args {
		types[i] = string(a.Type)
		if a.Required {
			types[i] += ", required"
		}
		names, width = max(names, len(a.Name)), max(width, len(types[i]))
	}
	for i, a := range args {
		fmt.Fprintf(b, "\n%s%-*s  %-*s  %s", indent, names, a.Name, width, types[i], a.Help)
		if len(a.Enum) > 0 {
			b.WriteString(" One of: " + strings.Join(a.Enum, ", ") + ".")
		}
		argText(b, a.Fields, indent+"  ")
	}
}

// The answer of GET /v1/actions, sorted by id.
//
//contract:app-call
type ActionsPage struct {
	Actions []ActionInfo `json:"actions"`
}

// The body of POST /v1/actions/{id}. agent names the agent that ran the command. Absent: a human ran it. command
// is the command words without the args, for example item create.
//
//contract:app-call
type ActionRequest struct {
	// The keys depend on the action. The CI actions are below (ci.json). A `ci.*` read action on a repo that
	// OverSire does not track answers notAllowed.\n\n
	// ci.log: args {repo, jobId, lines?} (lines 1 to 2000, default 200), data CILogView (P1).\n
	// ci.jobs: args {repo, runId, attempt?, fresh?}, data CIJobsDoc (P1).\n
	// ci.workflows: args {repo}, data CIWorkflows (P1).\n
	// ci.refresh: args {repo}, no data. The daemon fetches the runs of the repo once (P1).\n
	// ci.rerun, ci.rerunJob, ci.cancel, ci.dispatch, ci.approve: args CIActionRequest, data CIActionResult (P2).\n
	// ci.explain: args CIExplainRequest plus runId, data CIExplanation (P3). The daemon runs the AI task on a
	// cache miss.\n\n
	// vendor.install, vendor.remove: args VendorActionArgs, data VendorChange. Local CLI only.
	Args    json.RawMessage `json:"args" contract:"type=object"`
	Agent   string          `json:"agent,omitempty"`
	Command string          `json:"command,omitempty"`
}

// ok: the action ran. failed: the action ran and did not work. notAllowed: the action did not run (no such action,
// a bad arg, an unknown project or epic).
//
//contract:app-call
type AppCallStatus string

const (
	AppCallOK         AppCallStatus = "ok"
	AppCallFailed     AppCallStatus = "failed"
	AppCallNotAllowed AppCallStatus = "notAllowed"
)

// The answer of one action. summary is one short text for a human. data is the JSON result of a read action, for
// --json.
//
//contract:app-call
type AppCallResult struct {
	// The id of the call.
	ID      string        `json:"id" contract:"minLength=1"`
	Status  AppCallStatus `json:"status"`
	Summary string        `json:"summary"`
	// Any JSON value.
	Data json.RawMessage `json:"data,omitempty"`
}

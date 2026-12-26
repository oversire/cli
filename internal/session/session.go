// Package session holds the types of the agent sessions on a machine.
package session

// The time spans of the agent sessions. Contract: contract/schema/agent-span.json.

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

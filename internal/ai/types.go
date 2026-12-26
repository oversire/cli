package ai

import (
	"encoding/json"
	"time"

	"github.com/oversire/cli/internal/core/event"
)

// AIJobSession is the value of OVERSIRE_SESSION of a short AI job.
const AIJobSession = "ai-job"

// Go-only: AIInput is the input of an AI task.
//
//contract:ai-task
type AIInput struct {
	// The main input: item text, a log snippet, a diff.
	Text string `json:"text"`
	// Named extra inputs, for example labels or statuses.
	Context map[string]string `json:"context,omitempty"`
}

// Go-only: AITask is a unit of AI work (ai-task.json).
//
//contract:ai-task root
type AITask struct {
	Schema int    `json:"schema" contract:"const=1"`
	ID     string `json:"id" contract:"minLength=1"`
	// Open set: ping, triage, failureReason, digest, changeSummary, draft, tidy, order, sessionSummary, question,
	// status, recap. Old apps sent check and sessionEnd. No prompt exists for them now.
	Kind     string            `json:"kind"`
	Subject  *event.SubjectRef `json:"subject,omitempty"`
	Input    AIInput           `json:"input"`
	Deadline *time.Time        `json:"deadline,omitempty" contract:"format=date-time"`
}

// Tokens of one call or one turn.
//
//contract:ai-task
type AIUsage struct {
	Input  int64 `json:"input" contract:"minimum=0"`
	Output int64 `json:"output" contract:"minimum=0"`
	// Input tokens read from the cache.
	Cached *int64 `json:"cached,omitempty" contract:"minimum=0"`
	// When the engine knows the price.
	CostUSD *float64 `json:"costUSD,omitempty" contract:"minimum=0"`
}

// Store collection ai-results. The id is the task.
//
//contract:ai-task
type AIResult struct {
	Schema int    `json:"schema" contract:"const=1"`
	Task   string `json:"task"`
	// Open set: api-key, and later agentbinder and cloud.
	Engine string    `json:"engine"`
	Text   string    `json:"text"`
	At     time.Time `json:"at" contract:"format=date-time"`
	Usage  *AIUsage  `json:"usage,omitempty"`
}

// The body of PUT /v1/ai/key. An empty key deletes the key. format and baseURL come together: the pair that a
// person tested.
//
//contract:ai-task
type AIKeySet struct {
	Key     string `json:"key"`
	Format  string `json:"format,omitempty" contract:"enum=openai|anthropic"`
	BaseURL string `json:"baseURL,omitempty"`
}

// Collection ai-outputs. The result of one automatic AI job. The Macs of the user share it, so only the app that
// owns the automations runs the job (OVERSIRE-327). The id is <kind>:<subject>. hash is the hash of the job input:
// a record with another hash does not count for a new input. body is the app form of the result.
//
//contract:store
type AIOutput struct {
	ID string `json:"id" contract:"minLength=1 maxLength=600"`
	// Open set: ci-explanation, ci-digest, session-status, enhance-written (the mark that Enhance wrote its review
	// to the item), groom-review (the Groom result of a project, until Apply or Discard), ci-flaky (a flaky
	// workflow; the subject is repo|workflow, at is its last flaky run).
	Kind string `json:"kind" contract:"pattern=^[a-z][a-z0-9-]{0,63}$"`
	// An item key, a run key or a day.
	Subject string          `json:"subject" contract:"minLength=1 maxLength=500"`
	Hash    string          `json:"hash" contract:"maxLength=200"`
	Body    json.RawMessage `json:"body" contract:"type=object"`
	At      time.Time       `json:"at"`
}

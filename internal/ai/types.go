package ai

import (
	"encoding/json"
	"time"

	"github.com/oversire/cli/internal/core/event"
)

// AIJobSession is the value of OVERSIRE_SESSION of a short AI job.
const AIJobSession = "ai-job"

// AIInput is the input of an AI task.
type AIInput struct {
	Text    string            `json:"text"`
	Context map[string]string `json:"context,omitempty"`
}

// AITask is a unit of AI work (ai-task.json).
type AITask struct {
	Schema   int               `json:"schema"`
	ID       string            `json:"id"`
	Kind     string            `json:"kind"`
	Subject  *event.SubjectRef `json:"subject,omitempty"`
	Input    AIInput           `json:"input"`
	Deadline *time.Time        `json:"deadline,omitempty"`
}

// AIUsage holds the tokens of one call or one turn.
type AIUsage struct {
	Input   int64    `json:"input"`
	Output  int64    `json:"output"`
	Cached  *int64   `json:"cached,omitempty"`
	CostUSD *float64 `json:"costUSD,omitempty"`
}

// AIResult is the reply to an AITask.
type AIResult struct {
	Schema int       `json:"schema"`
	Task   string    `json:"task"`
	Engine string    `json:"engine"`
	Text   string    `json:"text"`
	At     time.Time `json:"at"`
	Usage  *AIUsage  `json:"usage,omitempty"`
}

// AIKeySet sets the key of the AI service. An empty key deletes it. Format and BaseURL come together.
type AIKeySet struct {
	Key     string `json:"key"`
	Format  string `json:"format,omitempty"`
	BaseURL string `json:"baseURL,omitempty"`
}

// AIOutput is a record of the store collection ai-outputs.
type AIOutput struct {
	ID      string          `json:"id"`
	Kind    string          `json:"kind"`
	Subject string          `json:"subject"`
	Hash    string          `json:"hash"`
	Body    json.RawMessage `json:"body"`
	At      time.Time       `json:"at"`
}

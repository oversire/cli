package wire

import (
	"encoding/json"
	"time"
)

// The records of the work queue and of its plan changes (store.json and suggestion.json).

// The start conditions of a queue entry, also the values of the start rule of a project.
const (
	QueueSlot     = "slot"
	QueueCIPassed = "ciPassed"
	QueueDone     = "done"
	QueueTonight  = "tonight"
)

// QueueLane is a record of queue-lanes. The id is the project.
type QueueLane struct {
	Project    string       `json:"project"` // ProjectRef.StoreKey
	Identifier string       `json:"identifier"`
	Entries    []QueueEntry `json:"entries"`
	Pins       []string     `json:"pins,omitempty"` // the pinned item keys, the first first
}

// QueueEntry is one item that waits in a lane.
type QueueEntry struct {
	Key       string    `json:"key"`
	Title     string    `json:"title"`
	Condition string    `json:"condition"`
	Added     time.Time `json:"added"`
	Source    string    `json:"source"`            // you, label or assignee
	Runbook   string    `json:"runbook,omitempty"` // empty: one session
}

// QueueTrigger is a record of queue-triggers: a key that a label or an assignee added one time. The id is the key.
type QueueTrigger struct {
	Key string    `json:"key"`
	At  time.Time `json:"at"`
}

// PlannerSettings is a record of planner-settings. The id is the project.
type PlannerSettings struct {
	Project       string    `json:"project"`
	Mode          string    `json:"mode"`
	HoldLimit     int       `json:"holdLimit"`
	Triggers      []string  `json:"triggers,omitempty"`
	SharedFeature string    `json:"sharedFeature"` // serial or parallel
	Slots         int       `json:"slots"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// The states of the ask of an agent to turn autopilot on.
const (
	AskWaits     = "waits"
	AskConfirmed = "confirmed"
	AskDeclined  = "declined"
)

// QueueAutopilot is a record of queue-autopilot: the Autopilot switch of a project. The id is the project.
type QueueAutopilot struct {
	Project     string             `json:"project"` // ProjectRef.StoreKey
	Identifier  string             `json:"identifier"`
	Mode        string             `json:"mode"` // on or off
	PausedUntil *time.Time         `json:"pausedUntil,omitempty"`
	Scope       *AutopilotScope    `json:"scope,omitempty"`
	Plans       string             `json:"plans,omitempty"` // auto or review; empty: auto
	AgentsMay   bool               `json:"agentsMay,omitempty"`
	Since       *time.Time         `json:"since,omitempty"`
	By          string             `json:"by,omitempty"` // human, or the name of the agent
	UpdatedAt   time.Time          `json:"updatedAt"`
	Ask         *QueueAutopilotAsk `json:"ask,omitempty"`
}

// QueueAutopilotAsk is the ask of an agent to turn autopilot on, with the options of its call. At is the time of the
// ask, then of the answer.
type QueueAutopilotAsk struct {
	Agent string    `json:"agent"`
	At    time.Time `json:"at"`
	State string    `json:"state"` // waits, confirmed or declined
	Slots int       `json:"slots,omitempty"`
	Epic  string    `json:"epic,omitempty"`
	Keys  []string  `json:"keys,omitempty"`
	Plans string    `json:"plans,omitempty"`
}

// QueueAutopilotItem is a record of queue-autopilot-items: an item that autopilot took. The id is the key.
type QueueAutopilotItem struct {
	Key       string    `json:"key"`
	Project   string    `json:"project"` // ProjectRef.StoreKey
	Step      string    `json:"step"`    // plan, ship or merge
	State     string    `json:"state"`   // running, waits, stopped, merged or skipped
	Stop      string    `json:"stop,omitempty"`
	Note      string    `json:"note,omitempty"`
	Run       string    `json:"run,omitempty"`
	StartedAt time.Time `json:"startedAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// QueueAutopilotGlobal is the record `all` of queue-autopilot-global: the pause of all projects.
type QueueAutopilotGlobal struct {
	ID          string     `json:"id"`
	PausedUntil *time.Time `json:"pausedUntil,omitempty"`
	Spec        string     `json:"spec,omitempty"`
	By          string     `json:"by,omitempty"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}

// Suggestion is a record of suggestions (suggestion.json). The queue reads the plan changes and decides them.
type Suggestion struct {
	ID             string          `json:"id"`
	Subject        json.RawMessage `json:"subject"`
	Kind           string          `json:"kind"`
	Title          string          `json:"title"`
	Body           string          `json:"body"`
	Proposal       json.RawMessage `json:"proposal,omitempty"`
	State          string          `json:"state"`
	DedupeKey      string          `json:"dedupeKey"`
	SubjectVersion string          `json:"subjectVersion"`
	CreatedAt      time.Time       `json:"createdAt"`
	ExpiresAt      time.Time       `json:"expiresAt"`
	DecidedAt      *time.Time      `json:"decidedAt,omitempty"`
	DecidedBy      string          `json:"decidedBy,omitempty"`
	JobRun         string          `json:"jobRun,omitempty"`
	Error          string          `json:"error,omitempty"`
	Edit           *SuggestionEdit `json:"edit,omitempty"`
}

// SuggestionEdit holds the lines of a plan change that the user cleared.
type SuggestionEdit struct {
	Drop []int `json:"drop"`
}

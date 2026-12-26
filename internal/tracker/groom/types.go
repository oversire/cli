package groom

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/oversire/cli/internal/tracker/enhance"
)

// Relation is the relation of a relate line, seen from the item in the keys.
type Relation struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

// Proposal is one line of a Groom review.
type Proposal struct {
	Kind        string    `json:"kind"`
	Keys        []string  `json:"keys"`
	Keep        string    `json:"keep,omitempty"`
	Parent      string    `json:"parent,omitempty"`
	Relation    *Relation `json:"relation,omitempty"`
	Title       string    `json:"title,omitempty"`
	Reason      string    `json:"reason"`
	Evidence    []string  `json:"evidence,omitempty"`
	Confidence  string    `json:"confidence"` // sure or maybe
	Description string    `json:"description,omitempty"`
}

// ID is the id of the line in the app.
func (p Proposal) ID() string { return p.Kind + ":" + strings.Join(p.Keys, ",") }

// Result is the result block of a Groom session.
type Result struct {
	Proposals []Proposal `json:"proposals"`
	Skipped   []string   `json:"skipped,omitempty"`
	Findings  []string   `json:"findings,omitempty"`
}

// State is the state of a review that has no result. A review with a result has none.
type State string

const (
	StateRunning State = "running"
	StateFailed  State = "failed"
)

// Review is the body of the ai-outputs record of kind groom-review.
type Review struct {
	Result  *Result                    `json:"result,omitempty"`
	Keys    []string                   `json:"keys"`   // the keys of the input
	Intake  map[string]json.RawMessage `json:"intake"` // the IntakeItem of each intake key
	Open    int                        `json:"open"`
	Scope   string                     `json:"scope"` // intake or all
	Skipped []string                   `json:"skipped"`
	Rounds  int                        `json:"rounds"`
	Worked  float64                    `json:"worked"` // the seconds of work, without the time of the questions
	At      time.Time                  `json:"at"`     // running: the time of the start of the turn
	State   State                      `json:"state,omitempty"`
	Error   string                     `json:"error,omitempty"`
	Reply   string                     `json:"reply,omitempty"` // the last text of the agent, when it has no result
}

// View is the data of groom.show.
type View struct {
	Projects []ViewProject         `json:"projects"`
	Project  string                `json:"project,omitempty"`
	Review   *Review               `json:"review,omitempty"`
	Session  *enhance.AskedSession `json:"session,omitempty"`
	Scope    *ViewScope            `json:"scope,omitempty"`
	Labels   []string              `json:"labels"`
	Last     *ViewLast             `json:"last,omitempty"`
}

type ViewProject struct {
	Key    string `json:"key"`
	Name   string `json:"name"`
	Intake bool   `json:"intake"`
	State  string `json:"state,omitempty"` // running, failed or ready
}

// ViewScope is what a run reads.
type ViewScope struct {
	Intake  int      `json:"intake"`
	Backlog int      `json:"backlog"`
	Skipped []string `json:"skipped"`
	Max     int      `json:"max"`
}

// ViewLast is the Groom that Undo can take back.
type ViewLast struct {
	At      time.Time `json:"at"`
	Changed []string  `json:"changed"` // the items that changed after it
}

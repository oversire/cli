package wire

import (
	"encoding/json"
	"strings"
	"time"
)

// GroomRelation is the relation of a relate line, seen from the item in the keys.
type GroomRelation struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

// GroomProposal is one line of a Groom review.
type GroomProposal struct {
	Kind        string         `json:"kind"`
	Keys        []string       `json:"keys"`
	Keep        string         `json:"keep,omitempty"`
	Parent      string         `json:"parent,omitempty"`
	Relation    *GroomRelation `json:"relation,omitempty"`
	Title       string         `json:"title,omitempty"`
	Reason      string         `json:"reason"`
	Evidence    []string       `json:"evidence,omitempty"`
	Confidence  string         `json:"confidence"` // sure or maybe
	Description string         `json:"description,omitempty"`
}

// ID is the id of the line in the app.
func (p GroomProposal) ID() string { return p.Kind + ":" + strings.Join(p.Keys, ",") }

// GroomResult is the result block of a Groom session.
type GroomResult struct {
	Proposals []GroomProposal `json:"proposals"`
	Skipped   []string        `json:"skipped,omitempty"`
	Findings  []string        `json:"findings,omitempty"`
}

// GroomState is the state of a review that has no result. A review with a result has none.
type GroomState string

const (
	GroomRunning GroomState = "running"
	GroomFailed  GroomState = "failed"
)

// GroomReview is the body of the ai-outputs record of kind groom-review.
type GroomReview struct {
	Result  *GroomResult               `json:"result,omitempty"`
	Keys    []string                   `json:"keys"`   // the keys of the input
	Intake  map[string]json.RawMessage `json:"intake"` // the IntakeItem of each intake key
	Open    int                        `json:"open"`
	Scope   string                     `json:"scope"` // intake or all
	Skipped []string                   `json:"skipped"`
	Rounds  int                        `json:"rounds"`
	Worked  float64                    `json:"worked"` // the seconds of work, without the time of the questions
	At      time.Time                  `json:"at"`     // running: the time of the start of the turn
	State   GroomState                 `json:"state,omitempty"`
	Error   string                     `json:"error,omitempty"`
	Reply   string                     `json:"reply,omitempty"` // the last text of the agent, when it has no result
}

// GroomView is the data of groom.show.
type GroomView struct {
	Projects []GroomProject `json:"projects"`
	Project  string         `json:"project,omitempty"`
	Review   *GroomReview   `json:"review,omitempty"`
	Session  *GroomSession  `json:"session,omitempty"`
	Scope    *GroomScope    `json:"scope,omitempty"`
	Labels   []string       `json:"labels"`
	Last     *GroomLast     `json:"last,omitempty"`
}

type GroomProject struct {
	Key    string `json:"key"`
	Name   string `json:"name"`
	Intake bool   `json:"intake"`
	State  string `json:"state,omitempty"` // running, failed or ready
}

type GroomSession struct {
	ID       string `json:"id"`
	Question string `json:"question,omitempty"` // the open question
}

// GroomScope is what a run reads.
type GroomScope struct {
	Intake  int      `json:"intake"`
	Backlog int      `json:"backlog"`
	Skipped []string `json:"skipped"`
	Max     int      `json:"max"`
}

// GroomLast is the Groom that Undo can take back.
type GroomLast struct {
	At      time.Time `json:"at"`
	Changed []string  `json:"changed"` // the items that changed after it
}

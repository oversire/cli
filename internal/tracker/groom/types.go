package groom

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/oversire/cli/internal/tracker/enhance"
)

// The relation of a relate line, seen from the item in keys.
//
//contract:groom GroomRelation
type Relation struct {
	// blocked_by, blocks or relates_to.
	Kind string `json:"kind" contract:"minLength=1"`
	// The other item.
	Key string `json:"key" contract:"minLength=1"`
}

// One line of the review. merge: keys has 2 or more keys, and keep is one of them. fold: keys has 1 key, and
// parent is set. relate: keys has 1 key, and relation is set.
//
//contract:groom GroomProposal
type Proposal struct {
	Kind string `json:"kind" contract:"ref=GroomKind"`
	// The items of the line, for example OVERSIRE-402.
	Keys []string `json:"keys" contract:"minItems=1 items.minLength=1"`
	// merge: the item that stays.
	Keep string `json:"keep,omitempty"`
	// fold: the key of the new parent.
	Parent   string    `json:"parent,omitempty"`
	Relation *Relation `json:"relation,omitempty"`
	// merge: a short name for the group.
	Title string `json:"title,omitempty"`
	// Why, in at most 25 words.
	Reason string `json:"reason"`
	// Commits, pull requests, or a file and a line.
	Evidence   []string `json:"evidence,omitempty"`
	Confidence string   `json:"confidence" contract:"enum=sure|maybe"` // sure or maybe
	// merge: the new description of keep, in Markdown.
	Description string `json:"description,omitempty"`
}

// ID is the id of the line in the app.
func (p Proposal) ID() string { return p.Kind + ":" + strings.Join(p.Keys, ",") }

// Go-only: Result is the result block of a Groom session.
//
//contract:groom GroomResult
type Result struct {
	Proposals []Proposal `json:"proposals"`
	// The keys that the agent did not check.
	Skipped []string `json:"skipped,omitempty"`
	// Short facts about the set.
	Findings []string `json:"findings,omitempty"`
}

// State is the state of a review that has no result. A review with a result has none.
type State string

const (
	StateRunning State = "running"
	StateFailed  State = "failed"
)

// The body of the ai-outputs record of kind groom-review. The subject is the store key of the project. A record
// with no result has a state.
//
//contract:groom GroomReview
type Review struct {
	Result *Result `json:"result,omitempty"`
	// The keys of the input, in upper case.
	Keys []string `json:"keys" contract:"items.minLength=1"`
	// The IntakeItem of each intake key.
	Intake map[string]json.RawMessage `json:"intake" contract:"values.as=internal/tracker/source.IntakeItem"`
	// The count of the items in the input.
	Open  int    `json:"open" contract:"minimum=0"`
	Scope string `json:"scope" contract:"enum=intake|all"` // intake or all
	// The keys that are not in the input, because they are busy.
	Skipped []string `json:"skipped"`
	// 1, plus one for each ask again.
	Rounds int `json:"rounds" contract:"minimum=1"`
	// The seconds of work, without the time of the questions.
	Worked float64 `json:"worked" contract:"minimum=0"`
	// running: the start of the turn. Else: the end of the turn.
	At time.Time `json:"at" contract:"format=date-time"` // running: the time of the start of the turn
	// Open set. running or failed. A record with a result has none.
	State State `json:"state,omitempty" contract:"open"`
	// failed: the text for the user.
	Error string `json:"error,omitempty"`
	// failed: the last text of the agent, cut to fit.
	Reply string `json:"reply,omitempty"` // the last text of the agent, when it has no result
}

// The data of the action groom.show: the projects, and the Groom of one project.
//
//contract:groom GroomView
type View struct {
	Projects []ViewProject `json:"projects"`
	// The identifier of the shown project.
	Project string                `json:"project,omitempty"`
	Review  *Review               `json:"review,omitempty"`
	Session *enhance.AskedSession `json:"session,omitempty"`
	// What a run with the given scope reads.
	Scope *ViewScope `json:"scope,omitempty"`
	// The labels of the loaded items of the project.
	Labels []string `json:"labels"`
	// The Groom that Undo can take back.
	Last *ViewLast `json:"last,omitempty"`
}

type ViewProject struct {
	// The project identifier.
	Key  string `json:"key"`
	Name string `json:"name"`
	// The tracker of the project has an intake.
	Intake bool `json:"intake"`
	// The state of its review: running, failed or ready. None without a review.
	State string `json:"state,omitempty"`
}

// ViewScope is what a run reads.
type ViewScope struct {
	Intake  int `json:"intake" contract:"minimum=0"`
	Backlog int `json:"backlog" contract:"minimum=0"`
	// The keys that the run does not read, because they are busy.
	Skipped []string `json:"skipped"`
	// The most items of one run.
	Max int `json:"max" contract:"minimum=1"`
}

// ViewLast is the Groom that Undo can take back.
type ViewLast struct {
	At time.Time `json:"at" contract:"format=date-time"`
	// The items that changed after it. Undo leaves them.
	Changed []string `json:"changed"`
}

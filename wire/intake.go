package wire

import (
	"time"

	"github.com/oversire/cli/internal/tracker/work"
)

// The intake list, which internal/tracker/work holds.
type (
	IntakeRow  = work.IntakeRow
	IntakeList = work.IntakeList
)

// AskedSession is the session of an AI review (Enhance, Groom).
type AskedSession struct {
	ID       string `json:"id"`
	Question string `json:"question,omitempty"` // the open question
}

// EnhanceResult is the JSON of the result block of an Enhance session.
type EnhanceResult struct {
	Verdict     string            `json:"verdict"`
	Description string            `json:"description"`
	Priority    string            `json:"priority,omitempty"`
	Labels      []string          `json:"labels"`
	Relations   []EnhanceRelation `json:"relations"`
	Findings    []string          `json:"findings"`
}

type EnhanceRelation struct {
	Kind   string `json:"kind"` // blocked_by, blocks, duplicate or relates_to
	Key    string `json:"key"`
	Reason string `json:"reason,omitempty"`
}

// EnhanceChange is one change that Apply can write. ID is a value of its skip list.
type EnhanceChange struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"` // description, priority, label, relation or duplicate
	Value    string `json:"value"`
	Old      string `json:"old,omitempty"`
	Relation string `json:"relation,omitempty"` // relation: its RelationKind
	Title    string `json:"title,omitempty"`    // of the other item
	Reason   string `json:"reason,omitempty"`
}

// EnhanceView is the data of enhance.show.
type EnhanceView struct {
	Target   string          `json:"target"`
	Project  string          `json:"project"`
	Intake   string          `json:"intake,omitempty"` // while the item is in the intake
	Title    string          `json:"title"`
	State    string          `json:"state"` // running, ready, failed or applied
	Result   *EnhanceResult  `json:"result,omitempty"`
	Original string          `json:"original"`
	Changes  []EnhanceChange `json:"changes"`
	Queue    bool            `json:"queue,omitempty"`
	Session  *AskedSession   `json:"session,omitempty"`
	Error    string          `json:"error,omitempty"`
	Reply    string          `json:"reply,omitempty"`
	At       time.Time       `json:"at"`
}

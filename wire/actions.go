package wire

import (
	"encoding/json"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/settings"
)

// The writes to a tracker, a code host and a CI. Contract: actions.json.

// ItemPatch is a write to a tracker item. A nil field stays as it is. "" removes Parent, StartDate,
// DueDate and Estimate. An empty list that is not nil clears.
type ItemPatch struct {
	Title        *string  `json:"title,omitempty"`
	Status       *string  `json:"status,omitempty"`   // status option id
	Priority     *string  `json:"priority,omitempty"` // priority option id
	Assignees    []string `json:"assignees,omitzero"` // person ids
	Labels       []string `json:"labels,omitzero"`    // label ids
	Parent       *string  `json:"parent,omitempty"`
	BodyMarkdown *string  `json:"bodyMarkdown,omitempty"`
	StartDate    *string  `json:"startDate,omitempty"` // YYYY-MM-DD
	DueDate      *string  `json:"dueDate,omitempty"`
	Estimate     *string  `json:"estimate,omitempty"`
	// Revision is the revision that the writer read. A tracker with no revisions ignores it.
	Revision *int64 `json:"revision,omitempty"`
}

// RelationKind is the kind of a relation, seen from the item that holds it.
type RelationKind string

const (
	RelBlockedBy RelationKind = "blockedBy"
	RelBlocks    RelationKind = "blocks"
	RelRelatesTo RelationKind = "relatesTo"
	RelDuplicate RelationKind = "duplicate"
)

// Inverse is the same relation, seen from the other item.
func (k RelationKind) Inverse() RelationKind {
	switch k {
	case RelBlockedBy:
		return RelBlocks
	case RelBlocks:
		return RelBlockedBy
	}
	return k
}

type ItemRelation struct {
	Kind RelationKind `json:"kind"`
	Item ItemRef      `json:"item"` // the other item
}

// RelationPatch is a write to the relations of one item.
type RelationPatch struct {
	Add    []ItemRelation `json:"add"`
	Remove []ItemRelation `json:"remove"`
}

// MarshalJSON writes [] for a nil list: the schema needs both lists.
func (p RelationPatch) MarshalJSON() ([]byte, error) {
	type plain RelationPatch
	if p.Add == nil {
		p.Add = []ItemRelation{}
	}
	if p.Remove == nil {
		p.Remove = []ItemRelation{}
	}
	return json.Marshal(plain(p))
}

type MergeMethod = settings.MergeMethod

const (
	MethodMerge  = settings.MethodMerge
	MethodRebase = settings.MethodRebase
	MethodSquash = settings.MethodSquash
)

type (
	ChangeActionType = code.ChangeActionType
	ChangeAction     = code.ChangeAction
)

const (
	ChangeApprove        = code.ChangeApprove
	ChangeRequestChanges = code.ChangeRequestChanges
	ChangeComment        = code.ChangeComment
	ChangeMerge          = code.ChangeMerge
	ChangeClose          = code.ChangeClose
)

type RunAction = checks.RunAction

const (
	RunRerun       = checks.RunRerun
	RunRerunFailed = checks.RunRerunFailed
	RunCancel      = checks.RunCancel
)

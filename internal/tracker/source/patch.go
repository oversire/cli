// Package source holds the seam of a tracker: its interfaces, its types, the read of one project and the event rows of
// that read. Each tracker adapter gives the seam.
package source

import (
	"encoding/json"

	"github.com/oversire/cli/internal/vendors"
)

// A write to a tracker item. A missing field stays as it is.
//
//contract:actions
type ItemPatch struct {
	Title *string `json:"title,omitempty"`
	// Status option id.
	Status *string `json:"status,omitempty"`
	// Priority option id.
	Priority *string `json:"priority,omitempty"`
	// Person ids.
	Assignees []string `json:"assignees,omitzero"`
	// Label ids.
	Labels []string `json:"labels,omitzero"`
	// Item id. An empty string removes the parent.
	Parent       *string `json:"parent,omitempty"`
	BodyMarkdown *string `json:"bodyMarkdown,omitempty"`
	// A day as YYYY-MM-DD. An empty string removes the date.
	StartDate *string `json:"startDate,omitempty" contract:"pattern=^(\\d{4}-\\d{2}-\\d{2})?$"`
	// A day as YYYY-MM-DD. An empty string removes the date.
	DueDate *string `json:"dueDate,omitempty" contract:"pattern=^(\\d{4}-\\d{2}-\\d{2})?$"`
	// The label of the tracker, for example M. An empty string removes it.
	Estimate *string `json:"estimate,omitempty"`
	// The revision that the writer read. The write fails when the title or the body changed after it. A tracker
	// with no revisions ignores it.
	Revision *int64 `json:"revision,omitempty"`
}

// The kind of a relation, seen from the item that holds it. A blocks B is the same relation as B blockedBy A. The
// tracker keeps the relations: OverSire keeps no second graph. A duplicate B: A tells the same problem as B, and B
// stays. Schema 2 added duplicate (Groom, OVERSIRE-336).
//
//contract:actions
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

//contract:actions
type ItemRelation struct {
	Kind RelationKind `json:"kind"`
	// The other item.
	Item vendors.ItemRef `json:"item"`
}

// A write to the relations of one item. The adapter adds before it removes.
//
//contract:actions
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

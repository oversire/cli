package wire

import "github.com/oversire/cli/internal/tracker/groom"

// The Groom types, which internal/tracker/groom holds.
type (
	GroomRelation = groom.Relation
	GroomProposal = groom.Proposal
	GroomResult   = groom.Result
	GroomReview   = groom.Review
	GroomState    = groom.State
	GroomView     = groom.View
	GroomProject  = groom.ViewProject
	GroomScope    = groom.ViewScope
	GroomLast     = groom.ViewLast
)

const (
	GroomRunning = groom.StateRunning
	GroomFailed  = groom.StateFailed
)

package wire

import "github.com/oversire/cli/internal/tracker/groom"

// The Groom types, which internal/tracker/groom holds.
type (
	GroomProposal = groom.Proposal
	GroomResult   = groom.Result
	GroomReview   = groom.Review
	GroomState    = groom.State
	GroomView     = groom.View
)

const (
	GroomRunning = groom.StateRunning
	GroomFailed  = groom.StateFailed
)

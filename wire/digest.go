package wire

import "github.com/oversire/cli/internal/session"

// The history types are in internal/session.
type (
	HistoryBudget = session.HistoryBudget
	LastTurn      = session.LastTurn
	SessionDigest = session.SessionDigest
)

const (
	DigestFromFile   = session.DigestFromFile
	DigestFromRunner = session.DigestFromRunner
	DefaultEarlier   = session.DefaultEarlier
	DefaultFull      = session.DefaultFull
	DefaultMaxChars  = session.DefaultMaxChars
)

func NewHistoryBudget(earlier, full, maxChars int) HistoryBudget {
	return session.NewHistoryBudget(earlier, full, maxChars)
}

// HistoryPayload asks for the history of a session as a SessionDigest.
type HistoryPayload struct {
	Session SessionRef     `json:"session"`
	Budget  *HistoryBudget `json:"budget,omitempty"`
}

func (HistoryPayload) Op() Op { return OpSessionHistory }

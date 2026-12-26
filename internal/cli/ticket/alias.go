package ticket

import (
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/groom"
)

// internal/session holds the session ledger and the test scope, and internal/tracker/groom the Groom check and the applied lines.
type (
	Actor         = groom.Actor
	AppliedLine   = groom.AppliedLine
	Caller        = session.Caller
	Ledger        = session.Ledger
	SessionLister = session.SessionLister
	SessionRecord = session.TicketSession
)

const ImpactedTests = session.ImpactedTests

var (
	AppliedDrafts = groom.AppliedDrafts
	CheckGroom    = groom.CheckGroom
	ErrNoDaemon   = session.ErrNoDaemon
	GroupOf       = session.GroupOf
	HasItem       = session.HasItem
	ItemOf        = session.ItemOf
	Live          = session.Live
	NewLedger     = session.NewLedger
	NormalKey     = session.NormalKey
	NormalProject = groom.NormalProject
	PlanItems     = session.PlanItems
	StartKeyFor   = session.StartKeyFor
)

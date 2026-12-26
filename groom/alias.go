// Package groom keeps the old names of internal/tracker/groom for the callers and the tests (OVERSIRE-1338).
package groom

import "github.com/oversire/cli/internal/tracker/groom"

type (
	Groom      = groom.Groom
	Last       = groom.Last
	Outcome    = groom.Outcome
	RunOptions = groom.RunOptions
	Runs       = groom.Runs
	Scope      = groom.Scope
	Undone     = groom.Undone
)

var (
	New        = groom.New
	NewJournal = groom.NewJournal
	NewRuns    = groom.NewRuns
)

// Package planner keeps the old names of internal/flow/planner for the callers and the tests (OVERSIRE-1437).
package planner

import flow "github.com/oversire/cli/internal/flow/planner"

type (
	Candidate = flow.Candidate
	Options   = flow.Options
	Signals   = flow.Signals
)

var NewSignals = flow.NewSignals

// Package launch keeps the old names of internal/flow/launch for the callers and the tests (OVERSIRE-1429).
package launch

import flow "github.com/oversire/cli/internal/flow/launch"

type (
	Ask     = flow.Ask
	Desk    = flow.Desk
	Options = flow.Options
	Started = flow.Started
)

var (
	NewDesk   = flow.NewDesk
	SavedRoot = flow.SavedRoot
	TabOf     = flow.TabOf
)

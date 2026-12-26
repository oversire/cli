// Package runbook starts runbook runs from the definitions of the home, and reads and controls the runs of all
// machines of the group.
package runbook

import (
	flow "github.com/oversire/cli/internal/flow/runbook"
	webserver "github.com/oversire/cli/internal/server"
)

// The definitions, the engine and its rows are in internal/flow/runbook, and the routes in internal/server.
type (
	Definitions = flow.Definitions
	DefOptions  = flow.DefOptions
	Engine      = flow.Engine
)

const MaxNote = flow.MaxNote

var (
	NewDefinitions = flow.NewDefinitions
	NewEngine      = flow.NewEngine
	NewRoutes      = webserver.NewRunbookRuns
	NewRunRows     = flow.NewRunRows
	NewStore       = flow.NewStore
)

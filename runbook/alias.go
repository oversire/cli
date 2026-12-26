// Package runbook keeps the old names of internal/flow/runbook and of the runbook routes for the callers and the tests
// (OVERSIRE-1429).
package runbook

import (
	flow "github.com/oversire/cli/internal/flow/runbook"
	webserver "github.com/oversire/cli/internal/server"
)

// The definitions, the engine, its rows, the starts and the runs are in internal/flow/runbook, and the routes in
// internal/server.
type (
	Definitions  = flow.Definitions
	DefOptions   = flow.DefOptions
	Engine       = flow.Engine
	GroupRuns    = flow.GroupRuns
	RunAsk       = flow.RunAsk
	Runs         = flow.Runs
	StartOptions = flow.StartOptions
	Starter      = flow.Starter
)

const MaxNote = flow.MaxNote

var (
	NewDefinitions = flow.NewDefinitions
	NewEngine      = flow.NewEngine
	NewRoutes      = webserver.NewRunbookRuns
	NewRunRows     = flow.NewRunRows
	NewRuns        = flow.NewRuns
	NewStarter     = flow.NewStarter
	NewStore       = flow.NewStore
)

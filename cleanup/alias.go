// Package cleanup keeps the old names of internal/flow/cleanup and of its actions for the callers and the tests
// (OVERSIRE-1441).
package cleanup

import (
	flow "github.com/oversire/cli/internal/flow/cleanup"
	webserver "github.com/oversire/cli/internal/server"
)

type (
	Cleaner = flow.Cleaner
	Options = flow.Options
)

var (
	NewActions = webserver.NewCleanupActions
	NewCleaner = flow.NewCleaner
)

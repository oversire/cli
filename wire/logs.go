package wire

import (
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/server"
)

// The shapes of the log routes (logs.json).
type (
	LogLine      = obs.LogLine
	LogsPage     = server.LogsPage
	LogsSettings = server.LogsSettings
	TraceRow     = server.TraceRow
	TracePage    = server.TracePage
)

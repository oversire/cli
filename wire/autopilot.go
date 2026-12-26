package wire

import "github.com/oversire/cli/internal/flow/queue"

// The data of the Autopilot actions is in internal/flow/queue.
type (
	AutopilotStatus   = queue.AutopilotStatus
	AutopilotHold     = queue.AutopilotHold
	AutopilotScope    = queue.AutopilotScope
	AutopilotRunning  = queue.AutopilotRunning
	AutopilotLimited  = queue.AutopilotLimited
	AutopilotNext     = queue.AutopilotNext
	AutopilotPreview  = queue.AutopilotPreview
	AutopilotRunbook  = queue.AutopilotRunbook
	AutopilotOverview = queue.AutopilotOverview
)

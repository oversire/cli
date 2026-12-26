package wire

import "github.com/oversire/cli/internal/flow/queue"

// The data of the Autopilot actions is in internal/flow/queue.
type (
	AutopilotStatus      = queue.AutopilotStatus
	AutopilotHold        = queue.AutopilotHold
	AutopilotScope       = queue.AutopilotScope
	AutopilotAsk         = queue.AutopilotAsk
	AutopilotRunning     = queue.AutopilotRunning
	AutopilotNeedsYou    = queue.AutopilotNeedsYou
	AutopilotLimited     = queue.AutopilotLimited
	AutopilotMerged      = queue.AutopilotMerged
	AutopilotNext        = queue.AutopilotNext
	AutopilotPreview     = queue.AutopilotPreview
	AutopilotOrderRow    = queue.AutopilotOrderRow
	AutopilotRunbooks    = queue.AutopilotRunbooks
	AutopilotRunbook     = queue.AutopilotRunbook
	AutopilotMerge       = queue.AutopilotMerge
	AutopilotOverview    = queue.AutopilotOverview
	AutopilotProjectLine = queue.AutopilotProjectLine
)

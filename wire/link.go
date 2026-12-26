package wire

import "github.com/oversire/cli/internal/fleet"

// The types of an open are in internal/fleet.
type (
	OpenRoute      = fleet.OpenRoute
	OpenRouteFrame = fleet.OpenRouteFrame
	OpenRequest    = fleet.OpenRequest
	OpenResult     = fleet.OpenResult
)

const (
	OpenCLI        = fleet.OpenCLI
	FrameOpenRoute = fleet.FrameOpenRoute
	OpenByInput    = fleet.OpenByInput
)

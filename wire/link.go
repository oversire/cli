package wire

import "github.com/oversire/cli/internal/fleet"

// The types of an open are in internal/fleet.
type (
	OpenSource     = fleet.OpenSource
	OpenRoute      = fleet.OpenRoute
	OpenRouteFrame = fleet.OpenRouteFrame
	OpenRequest    = fleet.OpenRequest
	OpenHow        = fleet.OpenHow
	OpenResult     = fleet.OpenResult
)

const (
	OpenWeb        = fleet.OpenWeb
	OpenCLI        = fleet.OpenCLI
	FrameOpenRoute = fleet.FrameOpenRoute
	OpenByClick    = fleet.OpenByClick
	OpenByInput    = fleet.OpenByInput
	OpenOn         = fleet.OpenOn
)

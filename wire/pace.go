package wire

import "github.com/oversire/cli/internal/flow/pace"

// The pace types are in internal/flow/pace.
type (
	PaceReserve  = pace.PaceReserve
	PaceSettings = pace.PaceSettings
	PacePage     = pace.PacePage
	PaceHold     = pace.PaceHold
)

func DefaultPaceSettings() PaceSettings { return pace.DefaultPaceSettings() }

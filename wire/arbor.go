package wire

import "github.com/oversire/cli/internal/code/arbor"

// The Arbor types of arbor.json are in internal/code/arbor.
type (
	ArborStateName = arbor.ArborStateName
	ArborInfo      = arbor.ArborInfo
	ArborState     = arbor.ArborState
	ArborSettings  = arbor.ArborSettings
)

const (
	ArborOff         = arbor.ArborOff
	ArborStarting    = arbor.ArborStarting
	ArborRunning     = arbor.ArborRunning
	ArborOld         = arbor.ArborOld
	ArborFailed      = arbor.ArborFailed
	ArborUnsupported = arbor.ArborUnsupported
)

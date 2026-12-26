package wire

import "github.com/oversire/cli/internal/flow/launch"

// The types of a start are in internal/flow/launch.
type (
	NewSession     = launch.NewSession
	SessionOptions = launch.SessionOptions
	SessionProject = launch.SessionProject
	SessionMachine = launch.SessionMachine
	AgentLink      = launch.AgentLink
)

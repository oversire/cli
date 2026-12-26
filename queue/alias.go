// Package queue keeps the old names of internal/flow/queue for the callers and the tests (OVERSIRE-1440).
package queue

import flow "github.com/oversire/cli/internal/flow/queue"

type (
	Autopilot        = flow.Autopilot
	AutopilotOptions = flow.AutopilotOptions
	Options          = flow.Options
	Pick             = flow.Pick
	Queue            = flow.Queue
	Row              = flow.Row
	Scope            = flow.Scope
	StartOptions     = flow.StartOptions
	Step             = flow.Step
)

const (
	StepMerge = flow.StepMerge
	StepPlan  = flow.StepPlan
	StepShip  = flow.StepShip
)

var (
	New          = flow.New
	NewAutopilot = flow.NewAutopilot
	ScopeKeys    = flow.ScopeKeys
)

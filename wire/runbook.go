package wire

import (
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/settings"
)

type (
	Review      = settings.Review
	RunbookStep = settings.RunbookStep
	Runbook     = settings.Runbook
)

// The types of a runbook run are in internal/flow/runbook.
type (
	SessionPlace    = runbook.SessionPlace
	RunbookStart    = runbook.RunbookStart
	RunState        = runbook.RunState
	StepState       = runbook.StepState
	StepRun         = runbook.StepRun
	RunbookRun      = runbook.RunbookRun
	Verdict         = runbook.Verdict
	StepDone        = runbook.StepDone
	StepPatch       = runbook.StepPatch
	ProjectRunbooks = runbook.ProjectRunbooks
)

const (
	PlaceTab           = runbook.PlaceTab
	PlaceWorkspace     = runbook.PlaceWorkspace
	RunOriginAutopilot = runbook.RunOriginAutopilot

	RunRunning = runbook.RunRunning
	RunGate    = runbook.RunGate
	RunPaused  = runbook.RunPaused
	RunDone    = runbook.RunDone
	RunFailed  = runbook.RunFailed
	RunStopped = runbook.RunStopped

	StepWaits    = runbook.StepWaits
	StepStarting = runbook.StepStarting
	StepWorking  = runbook.StepWorking
	StepAsks     = runbook.StepAsks
	StepPass     = runbook.StepPass
	StepGaps     = runbook.StepGaps
	StepComplete = runbook.StepComplete
	StepSkipped  = runbook.StepSkipped
	StepBlocked  = runbook.StepBlocked
	StepEnded    = runbook.StepEnded
	StepFailed   = runbook.StepFailed

	VerdictPass    = runbook.VerdictPass
	VerdictGaps    = runbook.VerdictGaps
	VerdictDone    = runbook.VerdictDone
	VerdictSkipped = runbook.VerdictSkipped
	VerdictBlocked = runbook.VerdictBlocked
)

// Package automation keeps the old names of internal/flow/automation for its tests (OVERSIRE-1442).
package automation

import flow "github.com/oversire/cli/internal/flow/automation"

type (
	Action      = flow.Action
	ActionKind  = flow.ActionKind
	Deps        = flow.Deps
	Flaky       = flow.Flaky
	Input       = flow.Input
	Job         = flow.Job
	Limit       = flow.Limit
	Memory      = flow.Memory
	Pilot       = flow.Pilot
	PilotDeps   = flow.PilotDeps
	PullRequest = flow.PullRequest
	SessionNote = flow.SessionNote
	Signal      = flow.Signal
	SignalKind  = flow.SignalKind
	WorkState   = flow.WorkState
	WriteBack   = flow.WriteBack
)

const (
	ActApprove = flow.ActApprove
	ActBack    = flow.ActBack
	ActFinish  = flow.ActFinish
	ActHolds   = flow.ActHolds
	ActMerge   = flow.ActMerge
	ActStart   = flow.ActStart
	ActStop    = flow.ActStop
	ActTurnOff = flow.ActTurnOff
	ActWaits   = flow.ActWaits

	SignalAsks      = flow.SignalAsks
	SignalBlocked   = flow.SignalBlocked
	SignalCodeReady = flow.SignalCodeReady
	SignalConflict  = flow.SignalConflict
	SignalDone      = flow.SignalDone
	SignalEnded     = flow.SignalEnded
	SignalGaps      = flow.SignalGaps
	SignalGate      = flow.SignalGate
	SignalLimited   = flow.SignalLimited
	SignalMerged    = flow.SignalMerged
	SignalNone      = flow.SignalNone
	SignalPlanReady = flow.SignalPlanReady
	SignalRunning   = flow.SignalRunning
	SignalUnknown   = flow.SignalUnknown
)

var (
	Decide         = flow.Decide
	Limits         = flow.Limits
	NewBinds       = flow.NewBinds
	NewEpicClose   = flow.NewEpicClose
	NewFlaky       = flow.NewFlaky
	NewMemory      = flow.NewMemory
	NewParentGuard = flow.NewParentGuard
	NewPilot       = flow.NewPilot
	NewRunner      = flow.NewRunner
	NewSessionNote = flow.NewSessionNote
	NewSweep       = flow.NewSweep
	NewWriteBack   = flow.NewWriteBack
	SignalOf       = flow.SignalOf
)

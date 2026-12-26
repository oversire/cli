package wire

import "github.com/oversire/cli/internal/flow/conduct"

// The types of a conductor run are in internal/flow/conduct.
type (
	ConductScopeKind   = conduct.ConductScopeKind
	ConductScope       = conduct.ConductScope
	ConductWorkerKind  = conduct.ConductWorkerKind
	ConductMergeGate   = conduct.ConductMergeGate
	ConductFinishMode  = conduct.ConductFinishMode
	ConductGates       = conduct.ConductGates
	ConductState       = conduct.ConductState
	ConductWorkerState = conduct.ConductWorkerState
	ConductConductor   = conduct.ConductConductor
	ConductTest        = conduct.ConductTest
	ConductDiffer      = conduct.ConductDiffer
	ConductReport      = conduct.ConductReport
	ConductGateRun     = conduct.ConductGateRun
	ConductGate        = conduct.ConductGate
	ConductMerge       = conduct.ConductMerge
	ConductFinish      = conduct.ConductFinish
	ConductWorker      = conduct.ConductWorker
	ConductLogLine     = conduct.ConductLogLine
	ConductRun         = conduct.ConductRun
	ConductStart       = conduct.ConductStart
	ConductNextRequest = conduct.ConductNextRequest
	ConductStartItem   = conduct.ConductStartItem
	ConductHeld        = conduct.ConductHeld
	ConductForecast    = conduct.ConductForecast
	ConductPreview     = conduct.ConductPreview
	ConductLaunched    = conduct.ConductLaunched
	ConductNext        = conduct.ConductNext
	ConductWorkerPatch = conduct.ConductWorkerPatch
)

const (
	ConductEpic      = conduct.ConductEpic
	ConductParent    = conduct.ConductParent
	ConductSubagent  = conduct.ConductSubagent
	ConductSession   = conduct.ConductSession
	MergeGateTouched = conduct.MergeGateTouched
	MergeGateEach    = conduct.MergeGateEach
	MergeGateOff     = conduct.MergeGateOff
	FinishMerge      = conduct.FinishMerge
	FinishStop       = conduct.FinishStop
	ConductRunning   = conduct.ConductRunning
	ConductPaused    = conduct.ConductPaused
	ConductFinishing = conduct.ConductFinishing
	ConductWaiting   = conduct.ConductWaiting
	ConductDone      = conduct.ConductDone
	ConductStopped   = conduct.ConductStopped
	WorkerOpen       = conduct.WorkerOpen
	WorkerStarting   = conduct.WorkerStarting
	WorkerWorking    = conduct.WorkerWorking
	WorkerParked     = conduct.WorkerParked
	WorkerReported   = conduct.WorkerReported
	WorkerBlocked    = conduct.WorkerBlocked
	WorkerMerged     = conduct.WorkerMerged
	WorkerSkipped    = conduct.WorkerSkipped
	MaxConductLog    = conduct.MaxConductLog
)

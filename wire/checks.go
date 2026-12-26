package wire

import "github.com/oversire/cli/internal/checks"

// The types of CI, Verify, test maps and findings. internal/checks holds them.

// ci.json
type (
	CICheckState     = checks.CICheckState
	CIRollupState    = checks.CIRollupState
	CIRun            = checks.CIRun
	CIRunsDoc        = checks.CIRunsDoc
	CIPRsDoc         = checks.CIPRsDoc
	CIStep           = checks.CIStep
	CIJob            = checks.CIJob
	CIFailureView    = checks.CIFailureView
	CIJobsDoc        = checks.CIJobsDoc
	CIHistoryEntry   = checks.CIHistoryEntry
	CIHistoryDoc     = checks.CIHistoryDoc
	CICheck          = checks.CICheck
	CIChecksDoc      = checks.CIChecksDoc
	CIBudget         = checks.CIBudget
	CIRepoState      = checks.CIRepoState
	CIStateDoc       = checks.CIStateDoc
	CIFreshness      = checks.CIFreshness
	CIRunView        = checks.CIRunView
	CIRollup         = checks.CIRollup
	CIRunsPage       = checks.CIRunsPage
	CIRunAnswer      = checks.CIRunAnswer
	CIFailuresAnswer = checks.CIFailuresAnswer
	CILogView        = checks.CILogView
	CIWorkflows      = checks.CIWorkflows
	CIActionRequest  = checks.CIActionRequest
	CIActionResult   = checks.CIActionResult
	CIExplainRequest = checks.CIExplainRequest
	CIExplanation    = checks.CIExplanation
	CIWatch          = checks.CIWatch
	CINotifyTarget   = checks.CINotifyTarget
	CIWaitUntil      = checks.CIWaitUntil
	CIWatchRequest   = checks.CIWatchRequest
	CIWatchAnswer    = checks.CIWatchAnswer
)

// verify-run.json
type (
	VerifyRunState        = checks.VerifyRunState
	VerifyAnswer          = checks.VerifyAnswer
	VerifyToolchain       = checks.VerifyToolchain
	VerifyAnswers         = checks.VerifyAnswers
	VerifyRun             = checks.VerifyRun
	VerifyMachines        = checks.VerifyMachines
	VerifyMachine         = checks.VerifyMachine
	VerifyAgain           = checks.VerifyAgain
	VerifyStall           = checks.VerifyStall
	VerifyRequest         = checks.VerifyRequest
	VerifyRunAnswer       = checks.VerifyRunAnswer
	VerifyRunsPage        = checks.VerifyRunsPage
	VerifyLog             = checks.VerifyLog
	VerifyLoad            = checks.VerifyLoad
	VerifyMachineSettings = checks.VerifyMachineSettings
	VerifyPlace           = checks.VerifyPlace
	VerifyPlacement       = checks.VerifyPlacement
	VerifyClaim           = checks.VerifyClaim
	VerifyClaimAnswer     = checks.VerifyClaimAnswer
	VerifyRemote          = checks.VerifyRemote
	VerifyPushCheck       = checks.VerifyPushCheck
	VerifyJobCover        = checks.VerifyJobCover
	VerifyRepoSettings    = checks.VerifyRepoSettings
	VerifyPushCheckAnswer = checks.VerifyPushCheckAnswer
	VerifyStatus          = checks.VerifyStatus
	VerifyStatusesPage    = checks.VerifyStatusesPage
	VerifySelection       = checks.VerifySelection
	UnitState             = checks.UnitState
)

// verify-stats.json
type (
	VerifyCounts       = checks.VerifyCounts
	VerifySlots        = checks.VerifySlots
	VerifyWaits        = checks.VerifyWaits
	VerifyRepoStats    = checks.VerifyRepoStats
	VerifyStats        = checks.VerifyStats
	VerifyBypassCounts = checks.VerifyBypassCounts
	VerifyBypassRow    = checks.VerifyBypassRow
	VerifyBypass       = checks.VerifyBypass
)

// test-map.json
type (
	TestMapKind     = checks.TestMapKind
	TestMapState    = checks.TestMapState
	TestMapTarget   = checks.TestMapTarget
	TestMapSource   = checks.TestMapSource
	TestMapAction   = checks.TestMapAction
	TestMapRule     = checks.TestMapRule
	TestMapUnit     = checks.TestMapUnit
	TestMapSuite    = checks.TestMapSuite
	TestMapProposal = checks.TestMapProposal
	TestMap         = checks.TestMap
	TestMapRevision = checks.TestMapRevision
	TestRead        = checks.TestRead
	TestGraphUnit   = checks.TestGraphUnit
	TestGraph       = checks.TestGraph
	TestDirCount    = checks.TestDirCount
	TestUnmapped    = checks.TestUnmapped
	TestSuspect     = checks.TestSuspect
	TestMapView     = checks.TestMapView
	TestMapsPage    = checks.TestMapsPage
	TestMapHistory  = checks.TestMapHistory
	TestMapOutline  = checks.TestMapOutline
	TestMapPut      = checks.TestMapPut
	TestMapRestore  = checks.TestMapRestore
	TestMapDecide   = checks.TestMapDecide
	TestMapExplain  = checks.TestMapExplain
	TestMapExport   = checks.TestMapExport
	UnitPass        = checks.UnitPass
	UnitPassQuery   = checks.UnitPassQuery
	UnitPassesPage  = checks.UnitPassesPage
)

// verify-finding.json
type (
	VerifyFindingState = checks.VerifyFindingState
	VerifyFixShape     = checks.VerifyFixShape
	VerifyEvidenceRun  = checks.VerifyEvidenceRun
	VerifyEvidence     = checks.VerifyEvidence
	VerifyFinding      = checks.VerifyFinding
	VerifyFindingPatch = checks.VerifyFindingPatch
	VerifyFindingsPage = checks.VerifyFindingsPage
	VerifyFindingsAI   = checks.VerifyFindingsAI
	VerifyNote         = checks.VerifyNote
)

// ci.json
const (
	CICheckRun      = checks.CICheckRun
	CICheckPending  = checks.CICheckPending
	CICheckRunning  = checks.CICheckRunning
	CICheckSuccess  = checks.CICheckSuccess
	CISourceWebhook = checks.CISourceWebhook
	CISourcePoll    = checks.CISourcePoll
	CIRunning       = checks.CIRunning
	CISuccess       = checks.CISuccess
	CIFailure       = checks.CIFailure
	CICancelled     = checks.CICancelled
	CINone          = checks.CINone
	CIUntilJob      = checks.CIUntilJob
	CIUntilRun      = checks.CIUntilRun
	CIUntilAll      = checks.CIUntilAll
)

// verify-run.json
const (
	VerifyQueued      = checks.VerifyQueued
	VerifyRunning     = checks.VerifyRunning
	VerifyPassed      = checks.VerifyPassed
	VerifyFailed      = checks.VerifyFailed
	VerifyCancelled   = checks.VerifyCancelled
	VerifyTimedOut    = checks.VerifyTimedOut
	VerifyError       = checks.VerifyError
	VerifyRan         = checks.VerifyRan
	VerifyShared      = checks.VerifyShared
	VerifyCached      = checks.VerifyCached
	PinSourceSettings = checks.PinSourceSettings
	EnvFaultDeps      = checks.EnvFaultDeps
	VerifyPlaceHeavy  = checks.VerifyPlaceHeavy
	VerifyPlaceAll    = checks.VerifyPlaceAll
	VerifyPlaceNone   = checks.VerifyPlaceNone
	PushCheckWarn     = checks.PushCheckWarn
	PushCheckBlock    = checks.PushCheckBlock
	PushCheckOff      = checks.PushCheckOff
	SelectSome        = checks.SelectSome
	UnitRun           = checks.UnitRun
	UnitCached        = checks.UnitCached
	UnitPassed        = checks.UnitPassed
	UnitFailed        = checks.UnitFailed
	UnitSuspect       = checks.UnitSuspect
)

// test-map.json
const (
	TestMapSwiftPM = checks.TestMapSwiftPM
	TestMapGo      = checks.TestMapGo
	TestMapXcode   = checks.TestMapXcode
	TestMapNode    = checks.TestMapNode
	TestMapCargo   = checks.TestMapCargo
	TestMapAI      = checks.TestMapAI
	TestMapManual  = checks.TestMapManual
	TestMapActive  = checks.TestMapActive
	TestMapOff     = checks.TestMapOff
	TargetNone     = checks.TargetNone
	TargetUnits    = checks.TargetUnits
	SourceDefault  = checks.SourceDefault
	MapCreated     = checks.MapCreated
	MapEdited      = checks.MapEdited
)

// verify-finding.json
const (
	FindingNew        = checks.FindingNew
	FindingInProgress = checks.FindingInProgress
	FindingIgnored    = checks.FindingIgnored
	SeverityHigh      = checks.SeverityHigh
	FixWorkOrder      = checks.FixWorkOrder
	FixShapeTimeout   = checks.FixShapeTimeout
	ByHuman           = checks.ByHuman
	ByAgent           = checks.ByAgent
)

var ErrBadCIUntil = checks.ErrBadCIUntil

func ParseCIWaitUntil(s string) (CIWaitUntil, error)   { return checks.ParseCIWaitUntil(s) }
func CIFailedConclusion(c string) bool                 { return checks.CIFailedConclusion(c) }
func ParseVerifyPin(s string) (VerifyToolchain, error) { return checks.ParseVerifyPin(s) }
func ParseVerifyOS(names []string) ([]string, error)   { return checks.ParseVerifyOS(names) }
func VerifyOSName(goos string) string                  { return checks.VerifyOSName(goos) }

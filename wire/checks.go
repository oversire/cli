package wire

import "github.com/oversire/cli/internal/checks"

// The types of CI, Verify, test maps and findings. internal/checks holds them.

// ci.json
type (
	CICheckState     = checks.CICheckState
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
	CIWaitUntil      = checks.CIWaitUntil
	CIWatchRequest   = checks.CIWatchRequest
	CIWatchAnswer    = checks.CIWatchAnswer
)

// verify-run.json
type (
	VerifyRunState        = checks.VerifyRunState
	VerifyToolchain       = checks.VerifyToolchain
	VerifyAnswers         = checks.VerifyAnswers
	VerifyRun             = checks.VerifyRun
	VerifyMachines        = checks.VerifyMachines
	VerifyAgain           = checks.VerifyAgain
	VerifyStall           = checks.VerifyStall
	VerifyRequest         = checks.VerifyRequest
	VerifyRunAnswer       = checks.VerifyRunAnswer
	VerifyRunsPage        = checks.VerifyRunsPage
	VerifyLog             = checks.VerifyLog
	VerifyLoad            = checks.VerifyLoad
	VerifyMachineSettings = checks.VerifyMachineSettings
	VerifyPlacement       = checks.VerifyPlacement
	VerifyClaim           = checks.VerifyClaim
	VerifyClaimAnswer     = checks.VerifyClaimAnswer
	VerifyRemote          = checks.VerifyRemote
	VerifyRepoSettings    = checks.VerifyRepoSettings
	VerifyPushCheckAnswer = checks.VerifyPushCheckAnswer
	VerifyStatus          = checks.VerifyStatus
	VerifyStatusesPage    = checks.VerifyStatusesPage
	VerifySelection       = checks.VerifySelection
)

// verify-stats.json
type (
	VerifyStats = checks.VerifyStats
)

// test-map.json
type (
	TestMapKind     = checks.TestMapKind
	TestMapTarget   = checks.TestMapTarget
	TestMapSource   = checks.TestMapSource
	TestMapAction   = checks.TestMapAction
	TestMapUnit     = checks.TestMapUnit
	TestMap         = checks.TestMap
	TestMapRevision = checks.TestMapRevision
	TestRead        = checks.TestRead
	TestGraph       = checks.TestGraph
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
	VerifyFixShape     = checks.VerifyFixShape
	VerifyFinding      = checks.VerifyFinding
	VerifyFindingPatch = checks.VerifyFindingPatch
	VerifyFindingsPage = checks.VerifyFindingsPage
	VerifyFindingsAI   = checks.VerifyFindingsAI
	VerifyNote         = checks.VerifyNote
)

// ci.json
const (
	CICheckRun     = checks.CICheckRun
	CICheckPending = checks.CICheckPending
	CICheckSuccess = checks.CICheckSuccess
	CISourcePoll   = checks.CISourcePoll
	CIUntilJob     = checks.CIUntilJob
	CIUntilRun     = checks.CIUntilRun
	CIUntilAll     = checks.CIUntilAll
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
	PinSourceSettings = checks.PinSourceSettings
	EnvFaultDeps      = checks.EnvFaultDeps
)

// test-map.json
const (
	TestMapXcode  = checks.TestMapXcode
	TestMapNode   = checks.TestMapNode
	TestMapCargo  = checks.TestMapCargo
	TestMapAI     = checks.TestMapAI
	TestMapManual = checks.TestMapManual
)

// verify-finding.json
const (
	SeverityHigh    = checks.SeverityHigh
	FixWorkOrder    = checks.FixWorkOrder
	FixShapeTimeout = checks.FixShapeTimeout
)

var ErrBadCIUntil = checks.ErrBadCIUntil

func ParseCIWaitUntil(s string) (CIWaitUntil, error)   { return checks.ParseCIWaitUntil(s) }
func CIFailedConclusion(c string) bool                 { return checks.CIFailedConclusion(c) }
func ParseVerifyPin(s string) (VerifyToolchain, error) { return checks.ParseVerifyPin(s) }
func ParseVerifyOS(names []string) ([]string, error)   { return checks.ParseVerifyOS(names) }
func VerifyOSName(goos string) string                  { return checks.VerifyOSName(goos) }

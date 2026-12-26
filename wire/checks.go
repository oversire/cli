package wire

import "github.com/oversire/cli/internal/checks"

// The types of CI, Verify, test maps and findings. internal/checks holds them.

// ci.json
type (
	CICheckState     = checks.CICheckState
	CIRollupState    = checks.CIRollupState
	CIRun            = checks.CIRun
	CIRunsDoc        = checks.CIRunsDoc
	CIPullRef        = checks.CIPullRef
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
	PullRow          = checks.PullRow
	CIRollup         = checks.CIRollup
	CIRunsPage       = checks.CIRunsPage
	CIRunAnswer      = checks.CIRunAnswer
	CIFailuresAnswer = checks.CIFailuresAnswer
	CILogView        = checks.CILogView
	CIWorkflow       = checks.CIWorkflow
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
	VerifySpan            = checks.VerifySpan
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
	VerifyRemoteLink      = checks.VerifyRemoteLink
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
	VerifyFindingState     = checks.VerifyFindingState
	VerifySeverity         = checks.VerifySeverity
	VerifyFixKind          = checks.VerifyFixKind
	VerifyFixShape         = checks.VerifyFixShape
	VerifyEvidenceRun      = checks.VerifyEvidenceRun
	VerifyEvidence         = checks.VerifyEvidence
	VerifyFinding          = checks.VerifyFinding
	FindingBy              = checks.FindingBy
	VerifyFindingPatch     = checks.VerifyFindingPatch
	VerifyFindingsPage     = checks.VerifyFindingsPage
	VerifyFindingAI        = checks.VerifyFindingAI
	VerifyNotePeriod       = checks.VerifyNotePeriod
	VerifyFindingsNote     = checks.VerifyFindingsNote
	VerifyFindingsAI       = checks.VerifyFindingsAI
	VerifyFindingsAIResult = checks.VerifyFindingsAIResult
	VerifyNote             = checks.VerifyNote
)

// ci.json
const (
	CICheckRun       = checks.CICheckRun
	CICheckStatus    = checks.CICheckStatus
	CICheckPending   = checks.CICheckPending
	CICheckRunning   = checks.CICheckRunning
	CICheckSuccess   = checks.CICheckSuccess
	CICheckFailure   = checks.CICheckFailure
	CICheckCancelled = checks.CICheckCancelled
	CICheckNeutral   = checks.CICheckNeutral
	CICheckSkipped   = checks.CICheckSkipped
	CISourceWebhook  = checks.CISourceWebhook
	CISourcePoll     = checks.CISourcePoll
	CIPending        = checks.CIPending
	CIRunning        = checks.CIRunning
	CISuccess        = checks.CISuccess
	CIFailure        = checks.CIFailure
	CICancelled      = checks.CICancelled
	CINone           = checks.CINone
	CIUntilJob       = checks.CIUntilJob
	CIUntilRun       = checks.CIUntilRun
	CIUntilAll       = checks.CIUntilAll
)

// verify-run.json
const (
	VerifyQueued       = checks.VerifyQueued
	VerifyRunning      = checks.VerifyRunning
	VerifyPassed       = checks.VerifyPassed
	VerifyFailed       = checks.VerifyFailed
	VerifyCancelled    = checks.VerifyCancelled
	VerifyTimedOut     = checks.VerifyTimedOut
	VerifyError        = checks.VerifyError
	VerifyRan          = checks.VerifyRan
	VerifyShared       = checks.VerifyShared
	VerifyCached       = checks.VerifyCached
	PinSourceSettings  = checks.PinSourceSettings
	SpanRunning        = checks.SpanRunning
	SpanPassed         = checks.SpanPassed
	SpanCached         = checks.SpanCached
	SpanFailed         = checks.SpanFailed
	SpanSkipped        = checks.SpanSkipped
	EnvFaultPrepare    = checks.EnvFaultPrepare
	EnvFaultToolchain  = checks.EnvFaultToolchain
	EnvFaultDeps       = checks.EnvFaultDeps
	EnvFaultTool       = checks.EnvFaultTool
	EnvFaultExit       = checks.EnvFaultExit
	VerifyPlaceHeavy   = checks.VerifyPlaceHeavy
	VerifyPlaceAll     = checks.VerifyPlaceAll
	VerifyPlaceNone    = checks.VerifyPlaceNone
	VerifyClaimCached  = checks.VerifyClaimCached
	VerifyClaimRunning = checks.VerifyClaimRunning
	VerifyClaimClaimed = checks.VerifyClaimClaimed
	PushCheckWarn      = checks.PushCheckWarn
	PushCheckBlock     = checks.PushCheckBlock
	PushCheckOff       = checks.PushCheckOff
	SelectOff          = checks.SelectOff
	SelectCached       = checks.SelectCached
	SelectSome         = checks.SelectSome
	SelectAll          = checks.SelectAll
	SelectFull         = checks.SelectFull
	UnitRun            = checks.UnitRun
	UnitCached         = checks.UnitCached
	UnitPassed         = checks.UnitPassed
	UnitFailed         = checks.UnitFailed
	UnitSuspect        = checks.UnitSuspect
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
	TargetAll      = checks.TargetAll
	TargetNone     = checks.TargetNone
	TargetUnits    = checks.TargetUnits
	SourceDefault  = checks.SourceDefault
	SourceUser     = checks.SourceUser
	SourceAI       = checks.SourceAI
	MapCreated     = checks.MapCreated
	MapEdited      = checks.MapEdited
	MapRefreshed   = checks.MapRefreshed
	MapProposed    = checks.MapProposed
	MapApproved    = checks.MapApproved
	MapRejected    = checks.MapRejected
	MapRestored    = checks.MapRestored
)

// verify-finding.json
const (
	FindingNew        = checks.FindingNew
	FindingOpen       = checks.FindingOpen
	FindingInProgress = checks.FindingInProgress
	FindingFixed      = checks.FindingFixed
	FindingIgnored    = checks.FindingIgnored
	SeverityHigh      = checks.SeverityHigh
	SeverityMedium    = checks.SeverityMedium
	SeverityLow       = checks.SeverityLow
	FixWorkOrder      = checks.FixWorkOrder
	FixItem           = checks.FixItem
	FixMapChange      = checks.FixMapChange
	FixShapeTimeout   = checks.FixShapeTimeout
	ByDetector        = checks.ByDetector
	ByHuman           = checks.ByHuman
	ByAgent           = checks.ByAgent
)

var ErrBadCIUntil = checks.ErrBadCIUntil

func IsExactVersion(v string) bool                     { return checks.IsExactVersion(v) }
func ParseCIWaitUntil(s string) (CIWaitUntil, error)   { return checks.ParseCIWaitUntil(s) }
func CIFailedConclusion(c string) bool                 { return checks.CIFailedConclusion(c) }
func ParseVerifyPin(s string) (VerifyToolchain, error) { return checks.ParseVerifyPin(s) }
func ParseVerifyOS(names []string) ([]string, error)   { return checks.ParseVerifyOS(names) }
func VerifyOSName(goos string) string                  { return checks.VerifyOSName(goos) }

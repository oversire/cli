package wire

import "github.com/oversire/cli/internal/session"

// The session types are in internal/session.
type (
	ProjectRef         = session.ProjectRef
	ItemRef            = session.ItemRef
	WorkspaceRef       = session.WorkspaceRef
	SessionRef         = session.SessionRef
	SessionPhase       = session.SessionPhase
	SessionReason      = session.SessionReason
	SessionView        = session.SessionView
	LimitResume        = session.LimitResume
	SessionLimit       = session.SessionLimit
	DaemonSession      = session.DaemonSession
	DaemonSessionsPage = session.DaemonSessionsPage
	SessionRow         = session.SessionRow
	SessionSummary     = session.SessionSummary
	MachineSessions    = session.MachineSessions
	ResumeRequest      = session.ResumeRequest
	SessionAccount     = session.SessionAccount
	RunnerSession      = session.RunnerSession

	RuntimeAgent         = session.RuntimeAgent
	RuntimeAgentsPage    = session.RuntimeAgentsPage
	DaemonRuntime        = session.DaemonRuntime
	RuntimeStream        = session.RuntimeStream
	RuntimePair          = session.RuntimePair
	DaemonRuntimesPage   = session.DaemonRuntimesPage
	DaemonRepo           = session.DaemonRepo
	DaemonReposPage      = session.DaemonReposPage
	DaemonTerminal       = session.DaemonTerminal
	DaemonWorkspace      = session.DaemonWorkspace
	DaemonWorkspacesPage = session.DaemonWorkspacesPage
	WorkspaceRemove      = session.WorkspaceRemove
	WorkspaceRemoval     = session.WorkspaceRemoval
	WorkspaceFile        = session.WorkspaceFile
	WorkspaceFiles       = session.WorkspaceFiles
	WorkspaceFilesResult = session.WorkspaceFilesResult

	RunnerQuestion      = session.RunnerQuestion
	QuestionOption      = session.QuestionOption
	QuestionVia         = session.QuestionVia
	DaemonQuestionItem  = session.DaemonQuestionItem
	DaemonQuestion      = session.DaemonQuestion
	DaemonQuestionsPage = session.DaemonQuestionsPage
	QuestionView        = session.QuestionView
	QuestionRowItem     = session.QuestionRowItem
	QuestionRow         = session.QuestionRow
	AnswerOutcome       = session.AnswerOutcome
	DaemonAnswerResult  = session.DaemonAnswerResult
	SessionHandover     = session.SessionHandover
	SessionAsk          = session.SessionAsk
	SessionAskReply     = session.SessionAskReply

	PermissionPrompt   = session.PermissionPrompt
	ApprovalRule       = session.ApprovalRule
	AskGroup           = session.AskGroup
	AfterLimitSettings = session.AfterLimitSettings
	ApprovalSettings   = session.ApprovalSettings
	KeepGoingPlan      = session.KeepGoingPlan
	SessionAuto        = session.SessionAuto
	KeepGoingSwitch    = session.KeepGoingSwitch

	HookEnv      = session.HookEnv
	HookState    = session.HookState
	HookSettings = session.HookSettings
	HarnessHooks = session.HarnessHooks
	ResumeOrder  = session.ResumeOrder
	HookAnswer   = session.HookAnswer

	Op                 = session.Op
	Payload            = session.Payload
	StopPayload        = session.StopPayload
	ReadPayload        = session.ReadPayload
	SendPayload        = session.SendPayload
	QuestionAnswer     = session.QuestionAnswer
	QuestionAnswerItem = session.QuestionAnswerItem
	PermissionAnswer   = session.PermissionAnswer
	WorkOrderResult    = session.WorkOrderResult
	LaunchRequest      = session.LaunchRequest
	LaunchTab          = session.LaunchTab
	AgentLaunch        = session.AgentLaunch

	HistoryBudget  = session.HistoryBudget
	LastTurn       = session.LastTurn
	SessionDigest  = session.SessionDigest
	HistoryPayload = session.HistoryPayload

	Message          = session.Message
	Unknown          = session.Unknown
	StreamView       = session.StreamView
	TurnTool         = session.TurnTool
	SessionTurn      = session.SessionTurn
	SessionTurnsPage = session.SessionTurnsPage
	StreamAttach     = session.StreamAttach
	StreamAck        = session.StreamAck
	StreamAttached   = session.StreamAttached
	StreamTurns      = session.StreamTurns
	StreamEnded      = session.StreamEnded
	StreamError      = session.StreamError
	StreamOp         = session.StreamOp
)

const (
	PhaseStarting            = session.PhaseStarting
	PhaseWorking             = session.PhaseWorking
	PhaseWaiting             = session.PhaseWaiting
	PhaseDone                = session.PhaseDone
	PhaseFailed              = session.PhaseFailed
	PhaseLimited             = session.PhaseLimited
	ReasonQuestion           = session.ReasonQuestion
	ReasonPermission         = session.ReasonPermission
	ReasonTurnEnd            = session.ReasonTurnEnd
	ReasonError              = session.ReasonError
	SessionViewChat          = session.SessionViewChat
	SessionViewTerminal      = session.SessionViewTerminal
	LimitPlanned             = session.LimitPlanned
	LimitUnknownReset        = session.LimitUnknownReset
	LimitOff                 = session.LimitOff
	LimitStopped             = session.LimitStopped
	LimitProviderPace        = session.LimitProviderPace
	SessionSourceHook        = session.SessionSourceHook
	SessionWaitingInput      = session.SessionWaitingInput
	SessionWaitingPermission = session.SessionWaitingPermission

	StreamLive   = session.StreamLive
	KindWorktree = session.KindWorktree
	KindFolder   = session.KindFolder
	KindMain     = session.KindMain

	QuestionSingle        = session.QuestionSingle
	QuestionMulti         = session.QuestionMulti
	QuestionFree          = session.QuestionFree
	ViaForm               = session.ViaForm
	ViaPermission         = session.ViaPermission
	ViaTurn               = session.ViaTurn
	ViaWaiting            = session.ViaWaiting
	QuestionApprove       = session.QuestionApprove
	AnswerSent            = session.AnswerSent
	AnswerAlreadyAnswered = session.AnswerAlreadyAnswered
	AnswerGone            = session.AnswerGone
	AnswerError           = session.AnswerError
	MaxAskText            = session.MaxAskText
	DefaultAskTimeout     = session.DefaultAskTimeout
	MaxAskTimeout         = session.MaxAskTimeout
	AskReadOnlyLine       = session.AskReadOnlyLine
	AskBusy               = session.AskBusy

	RuleWorktreeBash  = session.RuleWorktreeBash
	RuleWorktreeEdits = session.RuleWorktreeEdits
	RuleTestsBuilds   = session.RuleTestsBuilds
	RuleAllBash       = session.RuleAllBash
	GroupPush         = session.GroupPush
	GroupDeploy       = session.GroupDeploy
	GroupMerge        = session.GroupMerge
	GroupDeleteWork   = session.GroupDeleteWork
	GroupSystem       = session.GroupSystem
	GroupSecrets      = session.GroupSecrets
	KeepGoingHeld     = session.KeepGoingHeld
	KeepReasonHeld    = session.KeepReasonHeld
	VerdictAllowed    = session.VerdictAllowed
	VerdictHeld       = session.VerdictHeld

	HooksInstalled = session.HooksInstalled
	HooksMissing   = session.HooksMissing
	HooksUntrusted = session.HooksUntrusted
	HooksOutdated  = session.HooksOutdated
	HookExeMissing = session.HookExeMissing
	HookStale      = session.HookStale
	HookRemoved    = session.HookRemoved

	DigestFromFile   = session.DigestFromFile
	DigestFromRunner = session.DigestFromRunner
	DefaultEarlier   = session.DefaultEarlier
	DefaultFull      = session.DefaultFull
	DefaultMaxChars  = session.DefaultMaxChars

	ViewTerminal   = session.ViewTerminal
	ViewChat       = session.ViewChat
	SourceWire     = session.SourceWire
	RoleUser       = session.RoleUser
	RoleAssistant  = session.RoleAssistant
	RoleTool       = session.RoleTool
	ToolFailed     = session.ToolFailed
	OriginOverseer = session.OriginOverseer
	OriginSystem   = session.OriginSystem
	OpSnapshot     = session.OpSnapshot
	OpOutput       = session.OpOutput
)

var (
	ApprovalRuleList = session.ApprovalRuleList
	AskGroupList     = session.AskGroupList
)

func NewHistoryBudget(earlier, full, maxChars int) HistoryBudget {
	return session.NewHistoryBudget(earlier, full, maxChars)
}
func DefaultApprovalSettings() ApprovalSettings      { return session.DefaultApprovalSettings() }
func DecodeClientFrame(data []byte) (Message, error) { return session.DecodeClientFrame(data) }
func DecodeDaemonFrame(data []byte) (Message, error) { return session.DecodeDaemonFrame(data) }
func Encode(m Message) ([]byte, error)               { return session.Encode(m) }
func EncodeBinary(op StreamOp, seq uint64, data []byte) []byte {
	return session.EncodeBinary(op, seq, data)
}
func DecodeBinary(b []byte) (op StreamOp, seq uint64, data []byte, err error) {
	return session.DecodeBinary(b)
}

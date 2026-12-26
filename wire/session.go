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
	OfflineMachine     = session.OfflineMachine
	MachineSessions    = session.MachineSessions
	ResumeRequest      = session.ResumeRequest
	SessionAccount     = session.SessionAccount
	WaitEnd            = session.WaitEnd
	RunnerSessionState = session.RunnerSessionState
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
	WorkspaceKind        = session.WorkspaceKind
	DaemonWorkspace      = session.DaemonWorkspace
	DaemonWorkspacesPage = session.DaemonWorkspacesPage
	WorkspaceRemove      = session.WorkspaceRemove
	WorkspaceRemoval     = session.WorkspaceRemoval
	WorkspaceFile        = session.WorkspaceFile
	WorkspaceFiles       = session.WorkspaceFiles
	WorkspaceFilesResult = session.WorkspaceFilesResult

	QuestionKind        = session.QuestionKind
	RunnerQuestion      = session.RunnerQuestion
	RunnerQuestionItem  = session.RunnerQuestionItem
	QuestionOption      = session.QuestionOption
	QuestionVia         = session.QuestionVia
	QuestionSource      = session.QuestionSource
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
	KeepGoingReason    = session.KeepGoingReason
	KeepGoingPlan      = session.KeepGoingPlan
	SessionAuto        = session.SessionAuto
	KeepGoingSwitch    = session.KeepGoingSwitch
	ApprovalVerdict    = session.ApprovalVerdict
	HookApproval       = session.HookApproval

	HookEnv       = session.HookEnv
	HookState     = session.HookState
	HookSettings  = session.HookSettings
	HookProblem   = session.HookProblem
	HarnessHooks  = session.HarnessHooks
	HookError     = session.HookError
	ResumeOrder   = session.ResumeOrder
	HookOutput    = session.HookOutput
	FeedbackOrder = session.FeedbackOrder
	HookAnswer    = session.HookAnswer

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

	HistoryBudget  = session.HistoryBudget
	LastTurn       = session.LastTurn
	SessionDigest  = session.SessionDigest
	HistoryPayload = session.HistoryPayload

	Message          = session.Message
	Unknown          = session.Unknown
	StreamView       = session.StreamView
	StreamSource     = session.StreamSource
	LeaseHolder      = session.LeaseHolder
	TurnRole         = session.TurnRole
	ToolStatus       = session.ToolStatus
	TurnTool         = session.TurnTool
	TurnOrigin       = session.TurnOrigin
	SessionTurn      = session.SessionTurn
	SessionTurnsPage = session.SessionTurnsPage
	StreamAttach     = session.StreamAttach
	StreamAck        = session.StreamAck
	StreamControl    = session.StreamControl
	StreamRelease    = session.StreamRelease
	StreamSend       = session.StreamSend
	StreamInterrupt  = session.StreamInterrupt
	StreamAttached   = session.StreamAttached
	StreamResized    = session.StreamResized
	StreamLease      = session.StreamLease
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
	ReasonInterrupted        = session.ReasonInterrupted
	ReasonError              = session.ReasonError
	ReasonMonitoring         = session.ReasonMonitoring
	SessionViewChat          = session.SessionViewChat
	SessionViewTerminal      = session.SessionViewTerminal
	LimitPlanned             = session.LimitPlanned
	LimitUnknownReset        = session.LimitUnknownReset
	LimitOutOfRange          = session.LimitOutOfRange
	LimitOff                 = session.LimitOff
	LimitStopped             = session.LimitStopped
	LimitSent                = session.LimitSent
	LimitFailed              = session.LimitFailed
	LimitProviderPace        = session.LimitProviderPace
	SessionSourceHook        = session.SessionSourceHook
	SessionSourceOrca        = session.SessionSourceOrca
	SessionSourceWire        = session.SessionSourceWire
	MaxSessionPrompt         = session.MaxSessionPrompt
	MaxSessionLastMessage    = session.MaxSessionLastMessage
	SessionQueued            = session.SessionQueued
	SessionStarting          = session.SessionStarting
	SessionWorking           = session.SessionWorking
	SessionWaitingInput      = session.SessionWaitingInput
	SessionWaitingPermission = session.SessionWaitingPermission
	SessionDone              = session.SessionDone
	SessionFailed            = session.SessionFailed

	StreamLive     = session.StreamLive
	StreamTextOnly = session.StreamTextOnly
	KindWorktree   = session.KindWorktree
	KindFolder     = session.KindFolder
	KindMain       = session.KindMain

	QuestionSingle        = session.QuestionSingle
	QuestionMulti         = session.QuestionMulti
	QuestionFree          = session.QuestionFree
	ViaForm               = session.ViaForm
	ViaPermission         = session.ViaPermission
	ViaTurn               = session.ViaTurn
	ViaWaiting            = session.ViaWaiting
	SourceHook            = session.SourceHook
	SourceScreen          = session.SourceScreen
	SourceTranscript      = session.SourceTranscript
	QuestionApprove       = session.QuestionApprove
	OptionAllow           = session.OptionAllow
	OptionDeny            = session.OptionDeny
	QuestionOpen          = session.QuestionOpen
	QuestionSending       = session.QuestionSending
	QuestionAnswered      = session.QuestionAnswered
	QuestionRaced         = session.QuestionRaced
	QuestionGone          = session.QuestionGone
	AnswerSent            = session.AnswerSent
	AnswerAlreadyAnswered = session.AnswerAlreadyAnswered
	AnswerGone            = session.AnswerGone
	AnswerError           = session.AnswerError
	CodeFormChanged       = session.CodeFormChanged
	MaxAskText            = session.MaxAskText
	MaxAskReply           = session.MaxAskReply
	MaxAskScreenTail      = session.MaxAskScreenTail
	DefaultAskTimeout     = session.DefaultAskTimeout
	MaxAskTimeout         = session.MaxAskTimeout
	AskReadOnlyLine       = session.AskReadOnlyLine
	AskBusy               = session.AskBusy
	AskTimeout            = session.AskTimeout
	AskBadRequest         = session.AskBadRequest
	AskNoSession          = session.AskNoSession
	AskUnsupported        = session.AskUnsupported
	AskSendFailed         = session.AskSendFailed
	AskGone               = session.AskGone
	EndAnswer             = session.EndAnswer
	EndPrompt             = session.EndPrompt
	EndAgent              = session.EndAgent
	EndSessionEnd         = session.EndSessionEnd
	EndGone               = session.EndGone

	RuleWorktreeBash        = session.RuleWorktreeBash
	RuleWorktreeEdits       = session.RuleWorktreeEdits
	RuleTestsBuilds         = session.RuleTestsBuilds
	RuleAllBash             = session.RuleAllBash
	GroupPush               = session.GroupPush
	GroupDeploy             = session.GroupDeploy
	GroupMerge              = session.GroupMerge
	GroupDeleteWork         = session.GroupDeleteWork
	GroupSystem             = session.GroupSystem
	GroupSecrets            = session.GroupSecrets
	MaxKeepGoingReply       = session.MaxKeepGoingReply
	KeepGoingPlanned        = session.KeepGoingPlanned
	KeepGoingHeld           = session.KeepGoingHeld
	KeepGoingStopped        = session.KeepGoingStopped
	KeepGoingSkipped        = session.KeepGoingSkipped
	KeepReasonNotGoOn       = session.KeepReasonNotGoOn
	KeepReasonChoice        = session.KeepReasonChoice
	KeepReasonOptions       = session.KeepReasonOptions
	KeepReasonInquiry       = session.KeepReasonInquiry
	KeepReasonNotAnswerable = session.KeepReasonNotAnswerable
	KeepReasonHeld          = session.KeepReasonHeld
	KeepReasonLimit         = session.KeepReasonLimit
	KeepReasonFailed        = session.KeepReasonFailed
	VerdictAllowed          = session.VerdictAllowed
	VerdictHeld             = session.VerdictHeld

	HooksInstalled = session.HooksInstalled
	HooksMissing   = session.HooksMissing
	HooksUntrusted = session.HooksUntrusted
	HooksOutdated  = session.HooksOutdated
	HookExeMissing = session.HookExeMissing
	HookStale      = session.HookStale
	HookRemoved    = session.HookRemoved

	OpSessionStart   = session.OpSessionStart
	OpSessionRead    = session.OpSessionRead
	OpSessionHistory = session.OpSessionHistory

	DigestFromFile   = session.DigestFromFile
	DigestFromRunner = session.DigestFromRunner
	DefaultEarlier   = session.DefaultEarlier
	DefaultFull      = session.DefaultFull
	DefaultMaxChars  = session.DefaultMaxChars

	ViewTerminal   = session.ViewTerminal
	ViewChat       = session.ViewChat
	SourceStream   = session.SourceStream
	SourcePoll     = session.SourcePoll
	SourceWire     = session.SourceWire
	HolderYou      = session.HolderYou
	HolderOther    = session.HolderOther
	HolderDesktop  = session.HolderDesktop
	HolderNone     = session.HolderNone
	RoleUser       = session.RoleUser
	RoleAssistant  = session.RoleAssistant
	RoleTool       = session.RoleTool
	RoleSystem     = session.RoleSystem
	ToolRunning    = session.ToolRunning
	ToolDone       = session.ToolDone
	ToolFailed     = session.ToolFailed
	OriginUser     = session.OriginUser
	OriginOverseer = session.OriginOverseer
	OriginSystem   = session.OriginSystem
	OpSnapshot     = session.OpSnapshot
	OpOutput       = session.OpOutput
	OpInput        = session.OpInput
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

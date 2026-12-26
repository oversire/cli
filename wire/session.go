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
	LimitResume        = session.LimitResume
	SessionLimit       = session.SessionLimit
	DaemonSession      = session.DaemonSession
	DaemonSessionsPage = session.DaemonSessionsPage
	SessionSummary     = session.SessionSummary
	MachineSessions    = session.MachineSessions
	SessionAccount     = session.SessionAccount
	RunnerSession      = session.RunnerSession

	RuntimeAgentsPage    = session.RuntimeAgentsPage
	DaemonRuntime        = session.DaemonRuntime
	RuntimePair          = session.RuntimePair
	DaemonRuntimesPage   = session.DaemonRuntimesPage
	DaemonRepo           = session.DaemonRepo
	DaemonReposPage      = session.DaemonReposPage
	DaemonTerminal       = session.DaemonTerminal
	DaemonWorkspace      = session.DaemonWorkspace
	DaemonWorkspacesPage = session.DaemonWorkspacesPage
	WorkspaceRemove      = session.WorkspaceRemove
	WorkspaceRemoval     = session.WorkspaceRemoval
	WorkspaceFiles       = session.WorkspaceFiles
	WorkspaceFilesResult = session.WorkspaceFilesResult

	RunnerQuestion      = session.RunnerQuestion
	DaemonQuestion      = session.DaemonQuestion
	DaemonQuestionsPage = session.DaemonQuestionsPage
	QuestionView        = session.QuestionView
	QuestionRowItem     = session.QuestionRowItem
	QuestionRow         = session.QuestionRow
	DaemonAnswerResult  = session.DaemonAnswerResult
	SessionHandover     = session.SessionHandover
	SessionAsk          = session.SessionAsk
	SessionAskReply     = session.SessionAskReply

	PermissionPrompt   = session.PermissionPrompt
	AfterLimitSettings = session.AfterLimitSettings
	ApprovalSettings   = session.ApprovalSettings
	SessionAuto        = session.SessionAuto
	KeepGoingSwitch    = session.KeepGoingSwitch

	HookEnv      = session.HookEnv
	HookSettings = session.HookSettings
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

	HistoryBudget  = session.HistoryBudget
	LastTurn       = session.LastTurn
	SessionDigest  = session.SessionDigest
	HistoryPayload = session.HistoryPayload

	Message          = session.Message
	Unknown          = session.Unknown
	SessionTurn      = session.SessionTurn
	SessionTurnsPage = session.SessionTurnsPage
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
	ReasonError              = session.ReasonError
	LimitPlanned             = session.LimitPlanned
	LimitUnknownReset        = session.LimitUnknownReset
	LimitOff                 = session.LimitOff
	LimitStopped             = session.LimitStopped
	SessionSourceHook        = session.SessionSourceHook
	SessionWaitingInput      = session.SessionWaitingInput
	SessionWaitingPermission = session.SessionWaitingPermission

	KindWorktree = session.KindWorktree
	KindFolder   = session.KindFolder
	KindMain     = session.KindMain

	QuestionSingle  = session.QuestionSingle
	QuestionMulti   = session.QuestionMulti
	QuestionFree    = session.QuestionFree
	ViaForm         = session.ViaForm
	QuestionApprove = session.QuestionApprove
	AnswerSent      = session.AnswerSent
	AnswerError     = session.AnswerError
	MaxAskText      = session.MaxAskText
	AskReadOnlyLine = session.AskReadOnlyLine

	RuleWorktreeBash = session.RuleWorktreeBash
	RuleAllBash      = session.RuleAllBash
	GroupPush        = session.GroupPush
	GroupSystem      = session.GroupSystem

	DigestFromRunner = session.DigestFromRunner

	OpOutput = session.OpOutput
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

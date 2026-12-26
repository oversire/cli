package wire

import "github.com/oversire/cli/internal/agent"

// The agent types are in internal/agent.
type (
	AgentMode                 = agent.AgentMode
	AgentEnvVar               = agent.AgentEnvVar
	AgentDef                  = agent.AgentDef
	AgentView                 = agent.AgentView
	AgentList                 = agent.AgentList
	AgentTestRequest          = agent.AgentTestRequest
	AgentTestResult           = agent.AgentTestResult
	AgentModel                = agent.AgentModel
	AgentModels               = agent.AgentModels
	AgentProvider             = agent.AgentProvider
	AgentAccountLogin         = agent.AgentAccountLogin
	AgentAccountDef           = agent.AgentAccountDef
	AgentEnvPreview           = agent.AgentEnvPreview
	AgentAccountView          = agent.AgentAccountView
	AgentAccountCheckRequest  = agent.AgentAccountCheckRequest
	AgentAccountCheck         = agent.AgentAccountCheck
	AgentAccountImportRequest = agent.AgentAccountImportRequest
	ImportScript              = agent.ImportScript
	AgentAccountImportPlan    = agent.AgentAccountImportPlan
	ImportFailure             = agent.ImportFailure
	AgentAccountImportResult  = agent.AgentAccountImportResult
	AgentLogin                = agent.AgentLogin
	AgentLimitLevel           = agent.AgentLimitLevel
	AgentAccountSource        = agent.AgentAccountSource
	AgentAccountOrigin        = agent.AgentAccountOrigin
	AgentLimitWindow          = agent.AgentLimitWindow
	AgentLimits               = agent.AgentLimits
	AgentAccountError         = agent.AgentAccountError
	AgentAccount              = agent.AgentAccount
	AgentAccountAck           = agent.AgentAccountAck
	AgentAccountAckRequest    = agent.AgentAccountAckRequest
	AgentAccountAckResult     = agent.AgentAccountAckResult
	AgentLimitLevels          = agent.AgentLimitLevels
	AgentAccountsPage         = agent.AgentAccountsPage
	AgentAccountReport        = agent.AgentAccountReport
	AgentSecretRef            = agent.AgentSecretRef
	AgentSecretSet            = agent.AgentSecretSet
	AgentSecretKey            = agent.AgentSecretKey
	AgentSecretList           = agent.AgentSecretList
	AgentSecretResolve        = agent.AgentSecretResolve
	AgentSecretValues         = agent.AgentSecretValues
)

const (
	CollectionAgents        = agent.CollectionAgents
	CollectionAgentAccounts = agent.CollectionAgentAccounts
	AgentSecretAccount      = agent.AgentSecretAccount
	AgentSecretShared       = agent.AgentSecretShared
	AllAgents               = agent.AllAgents
	MaxEnvVars              = agent.MaxEnvVars
	MaxEnvValue             = agent.MaxEnvValue
	MaxAccountEnv           = agent.MaxAccountEnv
	LoginAccountName        = agent.LoginAccountName

	ModeAsk         = agent.ModeAsk
	ModePlan        = agent.ModePlan
	ModeAcceptEdits = agent.ModeAcceptEdits
	ModeSkip        = agent.ModeSkip

	ModelSourceWire = agent.ModelSourceWire
	ModelSourceNone = agent.ModelSourceNone
	ModelSourceOrca = agent.ModelSourceOrca

	RuntimeOrca     = agent.RuntimeOrca
	RuntimeOversire = agent.RuntimeOversire
	RuntimeCLI      = agent.RuntimeCLI

	ProviderAnthropic  = agent.ProviderAnthropic
	ProviderBedrock    = agent.ProviderBedrock
	ProviderVertex     = agent.ProviderVertex
	ProviderOpenRouter = agent.ProviderOpenRouter
	ProviderZAI        = agent.ProviderZAI
	ProviderOpenAI     = agent.ProviderOpenAI
	ProviderCustom     = agent.ProviderCustom

	AccountLoginSubscription = agent.AccountLoginSubscription
	AccountLoginOAuth        = agent.AccountLoginOAuth
	AccountLoginAPIKey       = agent.AccountLoginAPIKey

	AgentLoginSubscription = agent.AgentLoginSubscription
	AgentLoginAPIKey       = agent.AgentLoginAPIKey
	AgentLoginToken        = agent.AgentLoginToken
	AgentLoginUnknown      = agent.AgentLoginUnknown

	AgentLevelOK      = agent.AgentLevelOK
	AgentLevelWarn    = agent.AgentLevelWarn
	AgentLevelHigh    = agent.AgentLevelHigh
	AgentLevelReached = agent.AgentLevelReached
	AgentLevelUnknown = agent.AgentLevelUnknown

	AgentSourceSession = agent.AgentSourceSession
	AgentSourceProbe   = agent.AgentSourceProbe
	AgentSourceEvent   = agent.AgentSourceEvent

	OriginLogin    = agent.OriginLogin
	OriginSecret   = agent.OriginSecret
	OriginHomeUser = agent.OriginHomeUser

	AccountErrUnsupported = agent.AccountErrUnsupported
	AccountErrUnavailable = agent.AccountErrUnavailable
	AccountErrFailed      = agent.AccountErrFailed

	KindAgentChanged       = agent.KindAgentChanged
	KindAgentRemoved       = agent.KindAgentRemoved
	KindAccountSecretSet   = agent.KindAccountSecretSet
	KindLimitsWarned       = agent.KindLimitsWarned
	KindLimitsReached      = agent.KindLimitsReached
	KindLimitsReset        = agent.KindLimitsReset
	KindLimitsAcknowledged = agent.KindLimitsAcknowledged
)

var (
	ModelAliases            = agent.ModelAliases
	DefaultAgentLimitLevels = agent.DefaultAgentLimitLevels
)

func WithPlainRows(rows []AgentEnvVar, plain map[string]string) []AgentEnvVar {
	return agent.WithPlainRows(rows, plain)
}
func ModeFlags(harness string, m AgentMode) ([]string, bool) { return agent.ModeFlags(harness, m) }
func FlagProblems(flags []string) []string                   { return agent.FlagProblems(flags) }
func ValidAccountID(s string) bool                           { return agent.ValidAccountID(s) }
func LoginAccountID(harness string) string                   { return agent.LoginAccountID(harness) }
func LoginHarness(id string) (string, bool)                  { return agent.LoginHarness(id) }
func LoginLabel(harness string) string                       { return agent.LoginLabel(harness) }
func EnvProblems(env []AgentEnvVar, owner string) []string   { return agent.EnvProblems(env, owner) }
func ValidBaseURL(s string) bool                             { return agent.ValidBaseURL(s) }
func CheckEnvKey(key string) error                           { return agent.CheckEnvKey(key) }

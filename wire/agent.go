package wire

import "github.com/oversire/cli/internal/agent"

// The agent types are in internal/agent.
type (
	AgentMode                = agent.AgentMode
	AgentEnvVar              = agent.AgentEnvVar
	AgentDef                 = agent.AgentDef
	AgentList                = agent.AgentList
	AgentTestResult          = agent.AgentTestResult
	AgentModels              = agent.AgentModels
	AgentAccountDef          = agent.AgentAccountDef
	AgentEnvPreview          = agent.AgentEnvPreview
	AgentAccountView         = agent.AgentAccountView
	AgentAccountCheck        = agent.AgentAccountCheck
	AgentAccountImportPlan   = agent.AgentAccountImportPlan
	AgentAccountImportResult = agent.AgentAccountImportResult
	AgentLimitLevel          = agent.AgentLimitLevel
	AgentLimitWindow         = agent.AgentLimitWindow
	AgentLimits              = agent.AgentLimits
	AgentAccount             = agent.AgentAccount
	AgentAccountAck          = agent.AgentAccountAck
	AgentAccountAckRequest   = agent.AgentAccountAckRequest
	AgentAccountAckResult    = agent.AgentAccountAckResult
	AgentLimitLevels         = agent.AgentLimitLevels
	AgentAccountsPage        = agent.AgentAccountsPage
	AgentAccountReport       = agent.AgentAccountReport
	AgentSecretRef           = agent.AgentSecretRef
	AgentSecretSet           = agent.AgentSecretSet
	AgentSecretList          = agent.AgentSecretList
	AgentSecretResolve       = agent.AgentSecretResolve
	AgentSecretValues        = agent.AgentSecretValues
)

const (
	CollectionAgents  = agent.CollectionAgents
	AgentSecretShared = agent.AgentSecretShared
	AllAgents         = agent.AllAgents
	MaxEnvValue       = agent.MaxEnvValue
	MaxAccountEnv     = agent.MaxAccountEnv

	ModePlan = agent.ModePlan
	ModeSkip = agent.ModeSkip

	RuntimeOrca     = agent.RuntimeOrca
	RuntimeOversire = agent.RuntimeOversire

	ProviderAnthropic = agent.ProviderAnthropic
	ProviderBedrock   = agent.ProviderBedrock

	AccountLoginSubscription = agent.AccountLoginSubscription
	AccountLoginOAuth        = agent.AccountLoginOAuth

	AgentLevelOK      = agent.AgentLevelOK
	AgentLevelWarn    = agent.AgentLevelWarn
	AgentLevelHigh    = agent.AgentLevelHigh
	AgentLevelReached = agent.AgentLevelReached
	AgentLevelUnknown = agent.AgentLevelUnknown

	AgentSourceProbe = agent.AgentSourceProbe

	KindLimitsWarned       = agent.KindLimitsWarned
	KindLimitsReached      = agent.KindLimitsReached
	KindLimitsReset        = agent.KindLimitsReset
	KindLimitsAcknowledged = agent.KindLimitsAcknowledged
)

var (
	DefaultAgentLimitLevels = agent.DefaultAgentLimitLevels
)

func ModeFlags(harness string, m AgentMode) ([]string, bool) { return agent.ModeFlags(harness, m) }
func FlagProblems(flags []string) []string                   { return agent.FlagProblems(flags) }
func ValidAccountID(s string) bool                           { return agent.ValidAccountID(s) }
func LoginAccountID(harness string) string                   { return agent.LoginAccountID(harness) }
func LoginHarness(id string) (string, bool)                  { return agent.LoginHarness(id) }
func LoginLabel(harness string) string                       { return agent.LoginLabel(harness) }
func ValidBaseURL(s string) bool                             { return agent.ValidBaseURL(s) }
func CheckEnvKey(key string) error                           { return agent.CheckEnvKey(key) }

package wire

import "github.com/oversire/cli/internal/usage"

// The usage, span and price types are in internal/usage.
type (
	TokenCounts            = usage.TokenCounts
	TokenUsage             = usage.TokenUsage
	TokenUsageAppend       = usage.TokenUsageAppend
	TokenUsageAppendResult = usage.TokenUsageAppendResult
	TokenUsageRowsPage     = usage.TokenUsageRowsPage
	TokenUsagePage         = usage.TokenUsagePage

	SpanKind              = usage.SpanKind
	SpanTie               = usage.SpanTie
	AgentTimeSplit        = usage.AgentTimeSplit
	AgentSpan             = usage.AgentSpan
	AgentSpanAppend       = usage.AgentSpanAppend
	AgentSpanAppendResult = usage.AgentSpanAppendResult
	AgentSpanRowsPage     = usage.AgentSpanRowsPage
	AgentSpanReport       = usage.AgentSpanReport
	AgentSpanPage         = usage.AgentSpanPage
	AgentSpanTieRequest   = usage.AgentSpanTieRequest
	AgentSpanTieResult    = usage.AgentSpanTieResult
	AgentUntiedPage       = usage.AgentUntiedPage
	AgentTimePage         = usage.AgentTimePage

	RateRow          = usage.RateRow
	RateCard         = usage.RateCard
	AccountPricing   = usage.AccountPricing
	UsageCost        = usage.UsageCost
	RateCardView     = usage.RateCardView
	AccountPriceView = usage.AccountPriceView
	AgentPriceView   = usage.AgentPriceView
	PricesPage       = usage.PricesPage
)

const (
	MaxUsageAppend = usage.MaxUsageAppend
	UsageWork      = usage.UsageWork

	MaxSpanAppend   = usage.MaxSpanAppend
	SpanModel       = usage.SpanModel
	SpanMachine     = usage.SpanMachine
	SpanRemote      = usage.SpanRemote
	SpanYou         = usage.SpanYou
	SpanTool        = usage.SpanTool
	SpanSubagent    = usage.SpanSubagent
	SpanTranscript  = usage.SpanTranscript
	TieTask         = usage.TieTask
	TiePrompt       = usage.TiePrompt
	TieLedger       = usage.TieLedger
	TieSession      = usage.TieSession
	TieWorktree     = usage.TieWorktree
	TieParent       = usage.TieParent
	TieEpic         = usage.TieEpic
	TieAction       = usage.TieAction
	TieKeys         = usage.TieKeys
	TieCreated      = usage.TieCreated
	TieOrchestrator = usage.TieOrchestrator
	TieCarry        = usage.TieCarry
	TieManual       = usage.TieManual

	MaxCardRows         = usage.MaxCardRows
	MaxFee              = usage.MaxFee
	PricingSubscription = usage.PricingSubscription
	PricingCard         = usage.PricingCard
	PricingNone         = usage.PricingNone
	PeriodYearly        = usage.PeriodYearly
)

var (
	NormalModel = usage.NormalModel
)

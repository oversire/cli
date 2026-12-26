package wire

import "github.com/oversire/cli/internal/usage"

// The usage, span and price types are in internal/usage.
type (
	TokenCounts            = usage.TokenCounts
	UsagePhase             = usage.UsagePhase
	TokenUsage             = usage.TokenUsage
	TokenUsageAppend       = usage.TokenUsageAppend
	TokenUsageAppendResult = usage.TokenUsageAppendResult
	TokenUsageRowsPage     = usage.TokenUsageRowsPage
	TokenUsageGroup        = usage.TokenUsageGroup
	TokenUsageTotal        = usage.TokenUsageTotal
	TokenUsagePage         = usage.TokenUsagePage
	UsageQuery             = usage.UsageQuery

	SpanKind              = usage.SpanKind
	SpanSource            = usage.SpanSource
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
	AgentUntiedSession    = usage.AgentUntiedSession
	AgentUntiedPage       = usage.AgentUntiedPage
	AgentWaitStats        = usage.AgentWaitStats
	AgentTimePhase        = usage.AgentTimePhase
	AgentTimeItem         = usage.AgentTimeItem
	AgentTimeAgent        = usage.AgentTimeAgent
	AgentTimeSub          = usage.AgentTimeSub
	AgentTimeWaits        = usage.AgentTimeWaits
	AgentAtWork           = usage.AgentAtWork
	AgentTimeWall         = usage.AgentTimeWall
	AgentTimePage         = usage.AgentTimePage

	PricingKind      = usage.PricingKind
	PricePeriod      = usage.PricePeriod
	RateRow          = usage.RateRow
	RateCard         = usage.RateCard
	AccountPricing   = usage.AccountPricing
	CostKinds        = usage.CostKinds
	UsageCost        = usage.UsageCost
	RateCardView     = usage.RateCardView
	AccountPeriod    = usage.AccountPeriod
	CostExample      = usage.CostExample
	AccountPriceView = usage.AccountPriceView
	AgentPriceView   = usage.AgentPriceView
	UnpricedModel    = usage.UnpricedModel
	PricesPage       = usage.PricesPage
)

const (
	MaxUsageAppend     = usage.MaxUsageAppend
	UsagePlan          = usage.UsagePlan
	UsageSpecCheck     = usage.UsageSpecCheck
	UsageWork          = usage.UsageWork
	UsageReview        = usage.UsageReview
	UsageOrchestration = usage.UsageOrchestration
	UsageOther         = usage.UsageOther

	MaxSpanAppend     = usage.MaxSpanAppend
	SpanModel         = usage.SpanModel
	SpanMachine       = usage.SpanMachine
	SpanRemote        = usage.SpanRemote
	SpanYou           = usage.SpanYou
	SpanTool          = usage.SpanTool
	SpanSubagent      = usage.SpanSubagent
	SpanTranscript    = usage.SpanTranscript
	SpanHook          = usage.SpanHook
	SpanDaemon        = usage.SpanDaemon
	TieTask           = usage.TieTask
	TiePrompt         = usage.TiePrompt
	TieLedger         = usage.TieLedger
	TieSession        = usage.TieSession
	TieWorktree       = usage.TieWorktree
	TieParent         = usage.TieParent
	TieEpic           = usage.TieEpic
	TieAction         = usage.TieAction
	TieKeys           = usage.TieKeys
	TieCreated        = usage.TieCreated
	TieOrchestrator   = usage.TieOrchestrator
	TieCarry          = usage.TieCarry
	TieManual         = usage.TieManual
	AgentMain         = usage.AgentMain
	MaxUntiedSessions = usage.MaxUntiedSessions

	CollectionRateCards   = usage.CollectionRateCards
	CollectionAgentPrices = usage.CollectionAgentPrices
	BuiltInCard           = usage.BuiltInCard
	MaxCardRows           = usage.MaxCardRows
	MaxFee                = usage.MaxFee
	PricingSubscription   = usage.PricingSubscription
	PricingCard           = usage.PricingCard
	PricingNone           = usage.PricingNone
	PeriodMonthly         = usage.PeriodMonthly
	PeriodYearly          = usage.PeriodYearly
)

var (
	ValidCardID = usage.ValidCardID
	NormalModel = usage.NormalModel
)

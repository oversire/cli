package contract

import "time"

// Go-only: the records of the cloud that no Go type of a module has.

// The account segment of the webhook URLs: /hooks/github/<route> and /hooks/plane/<route>.<workspace>.
//
//contract:account HookRoute pattern=^[0-9a-f]{16}$
type HookRoute string

// A client shows the state. A runner does work orders. A reporter is the home daemon. It only reports waits for cloud
// alerts (alerts.json). A device has one role only.
//
//contract:account DeviceRole enum=client|runner|reporter
type DeviceRole string

// One OverSire Cloud account. One user for each account.
//
//contract:account
type OverSireAccount struct {
	ID             string    `json:"id" contract:"minLength=1"`
	Email          string    `json:"email" contract:"minLength=3"`
	CreatedAt      time.Time `json:"createdAt"`
	Plan           string    `json:"plan" contract:"minLength=1"`
	HookRoute      HookRoute `json:"hookRoute"`
	StripeCustomer string    `json:"stripeCustomer,omitempty"`
}

// Go-only: the file account.json itself.
//
//contract:account root
type AccountConfig struct {
	Account    any               `json:"account" contract:"ref=refs.AccountID"`
	Values     map[string]string `json:"values"`
	SecretKeys []string          `json:"secretKeys"`
}

//contract:ai-endpoint
type AIEndpoint struct {
	ID string `json:"id" contract:"minLength=1"`
	// The wire format of the API.
	Format  string `json:"format" contract:"enum=openai|anthropic"`
	BaseURL string `json:"baseURL" contract:"format=uri"`
	// The name of the Worker secret that holds the API key, for example DEEPSEEK_KEY. Never the key.
	KeySecret string `json:"keySecret" contract:"minLength=1"`
	// The endpoint supports tool calls.
	Tools bool `json:"tools"`
	// The endpoint supports structured (JSON Schema) output.
	Structured bool `json:"structured"`
}

//contract:ai-endpoint
type AIPrice struct {
	InputPerMTok  int `json:"inputPerMTok" contract:"minimum=0"`
	OutputPerMTok int `json:"outputPerMTok" contract:"minimum=0"`
	CachedPerMTok int `json:"cachedPerMTok" contract:"minimum=0"`
}

//contract:ai-endpoint
type AIRoute struct {
	// The AITask kind.
	TaskKind string `json:"taskKind" contract:"minLength=1"`
	// The AIEndpoint id.
	Endpoint string `json:"endpoint" contract:"minLength=1"`
	Model    string `json:"model" contract:"minLength=1"`
	// Open set: low, medium, high. Missing: the model default.
	Effort          string  `json:"effort,omitempty"`
	MaxTurns        int     `json:"maxTurns" contract:"minimum=1"`
	MaxInputTokens  int     `json:"maxInputTokens" contract:"minimum=1"`
	MaxOutputTokens int     `json:"maxOutputTokens" contract:"minimum=1"`
	Price           AIPrice `json:"price"`
}

// main: the main agent of the session. helper: a subagent.
//
//contract:alerts AlertAgent enum=main|helper
type AlertAgent string

// Why the cloud sent no alert. beforeOn: the wait started before the alerts were on. failed: each channel failed.
//
//contract:alerts SkipReason enum=answered|newPrompt|agentContinued|sessionEnded|sessionGone|alertsOff|requestOff|notPaid|noChannel|beforeOn|failed
type SkipReason string

//contract:billing
type MicroUSD int64

// Collection usage. One row for each model call. It is the audit log.
//
//contract:billing
type UsageRow struct {
	ID string    `json:"id" contract:"minLength=1"`
	At time.Time `json:"at"`
	// The JobRun id.
	JobRun string `json:"jobRun"`
	// The AITask kind.
	TaskKind string `json:"taskKind"`
	// The AIEndpoint id.
	Endpoint     string   `json:"endpoint"`
	Model        string   `json:"model"`
	InputTokens  int      `json:"inputTokens" contract:"minimum=0"`
	OutputTokens int      `json:"outputTokens" contract:"minimum=0"`
	CachedTokens int      `json:"cachedTokens" contract:"minimum=0"`
	CostMicroUSD MicroUSD `json:"costMicroUSD" contract:"minimum=0"`
}

//contract:billing LedgerKind enum=grant|topup|usage|refund|adjust
type LedgerKind string

// Collection ledger. Append only. The amount is signed: a grant or a top-up is positive, usage is negative.
//
//contract:billing
type LedgerEntry struct {
	ID             string     `json:"id" contract:"minLength=1"`
	At             time.Time  `json:"at"`
	Kind           LedgerKind `json:"kind"`
	AmountMicroUSD MicroUSD   `json:"amountMicroUSD"`
	// A UsageRow id or a Stripe event id.
	Ref  string `json:"ref,omitempty"`
	Note string `json:"note,omitempty"`
}

// When the balance goes below the threshold, the hub buys the amount.
//
//contract:billing
type AutoTopUp struct {
	AmountMicroUSD    MicroUSD `json:"amountMicroUSD" contract:"minimum=5000000"`
	ThresholdMicroUSD MicroUSD `json:"thresholdMicroUSD" contract:"minimum=0"`
}

// Collection billing, one record with the id state. The hub computes it from the ledger.
//
//contract:billing
type BillingState struct {
	// Open set: cloud.
	Plan              string     `json:"plan"`
	PeriodStart       time.Time  `json:"periodStart"`
	PeriodEnd         time.Time  `json:"periodEnd"`
	GrantMicroUSD     MicroUSD   `json:"grantMicroUSD" contract:"minimum=0"`
	GrantUsedMicroUSD MicroUSD   `json:"grantUsedMicroUSD" contract:"minimum=0"`
	BalanceMicroUSD   MicroUSD   `json:"balanceMicroUSD"`
	DailyCapMicroUSD  MicroUSD   `json:"dailyCapMicroUSD" contract:"minimum=0"`
	AutoTopUp         *AutoTopUp `json:"autoTopUp,omitempty"`
	Notice80Sent      bool       `json:"notice80Sent"`
}

// Collection jobs.
//
//contract:jobs
type Job struct {
	ID string `json:"id" contract:"minLength=1"`
	// Open set: triage, failureReason, digest, changeSummary, tidy, memoryUpkeep, plan. The plan job (the Planner)
	// orders the entries of one queue lane and proposes relations and code areas. It needs a paid plan. Schema 1 named
	// it sequence.
	Kind    string     `json:"kind"`
	Trigger JobTrigger `json:"trigger"`
	// The subjects that the job looks at. Empty: all subjects of the account.
	Scope   []any `json:"scope" contract:"items.ref=refs.SubjectRef"`
	Enabled bool  `json:"enabled"`
	// What the job can do with its result. The only value now is suggest.
	Autonomy string `json:"autonomy" contract:"enum=suggest"`
	// The id of the last JobRun.
	LastRun string `json:"lastRun,omitempty"`
}

// When the job runs.
//
//contract:jobs
//contract:raw {"oneOf":[
//contract:raw {"type":"object","properties":{"type":{"const":"schedule"},"cron":{"description":"Five-field cron, UTC. For example 0 7 * * *.","type":"string","minLength":1}},"required":["type","cron"],"additionalProperties":false},
//contract:raw {"type":"object","properties":{"type":{"const":"event"},"filter":{"$ref":"#/$defs/EventFilter"}},"required":["type","filter"],"additionalProperties":false},
//contract:raw {"type":"object","properties":{"type":{"const":"manual"}},"required":["type"],"additionalProperties":false}]}
type JobTrigger any

// The ProviderEvent values that start the job. An empty or missing list matches all.
//
//contract:jobs
type EventFilter struct {
	// ProviderEvent kind values.
	Kinds []string `json:"kinds,omitempty"`
	// ProviderEvent action values.
	Actions   []string     `json:"actions,omitempty"`
	Providers []ProviderID `json:"providers,omitempty"`
}

//contract:jobs JobOutcome enum=running|suggested|nothing|skipped|capped|failed
type JobOutcome string

// Collection job-runs. One run of a job.
//
//contract:jobs
type JobRun struct {
	ID string `json:"id" contract:"minLength=1"`
	// The Job id.
	Job       string     `json:"job"`
	StartedAt time.Time  `json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
	Outcome   JobOutcome `json:"outcome"`
	// The UsageRow ids of the model calls of the run.
	Usage []string `json:"usage"`
	// The Suggestion ids that the run wrote.
	Suggestions []string `json:"suggestions,omitempty"`
	Error       string   `json:"error,omitempty"`
}

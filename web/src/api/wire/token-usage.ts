// Generated from contract/schema/token-usage.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as agentAccount from './agent-account'
import type * as agentSpan from './agent-span'
import type * as daemon from './daemon'

export type CostKinds = {
  cacheRead: number
  cacheWrite1h: number
  cacheWrite5m: number
  input: number
  output: number
}

export type Date = string

export type TokenCounts = {
  cacheRead: number
  cacheWrite1h: number
  cacheWrite5m: number
  input: number
  output: number
  reasoning: number
}

export type TokenUsage = {
  account?: string
  agent?: string
  at: Date
  harness: string
  id: string
  item?: string
  machine: daemon.MachineName
  model: string
  observedAccount?: agentAccount.AgentAccountID
  parentItem?: string
  phase: UsagePhase
  project?: string
  repo?: string
  role?: string
  runtime?: string
  session: string
  subagent?: string
  subagentTask?: string
  subagentType?: string
  tie?: agentSpan.AgentSpanTie
  tokens: TokenCounts
}

export type TokenUsageAppend = {
  rows: TokenUsage[]
}

export type TokenUsageAppendResult = {
  accepted: number
  head: number
}

export type TokenUsageGroup = {
  agents?: number
  cost?: UsageCost
  first: Date
  key: Record<string, string>
  last: Date
  messages: number
  models: string[]
  phase?: UsagePhase
  subagentTask?: string
  subagentType?: string
  tokens: TokenCounts
}

export type TokenUsagePage = {
  by: string[]
  groups: TokenUsageGroup[]
  more: boolean
  since: Date
  total: TokenUsageTotal
  tz: string
  until: Date
}

export type TokenUsageRowsPage = {
  more: boolean
  next: number
  rows: TokenUsage[]
}

export type TokenUsageTotal = {
  cost?: UsageCost
  messages: number
  tokens: TokenCounts
}

export type UsageCost = {
  byKind?: CostKinds
  listUsd: number
  provisional: boolean
  unpricedModels?: string[]
  unpricedTokens: number
  usd: number
}

export type UsagePhase = string

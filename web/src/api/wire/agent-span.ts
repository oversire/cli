// Generated from contract/schema/agent-span.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as daemon from './daemon'
import type * as event from './event'
import type * as tokenUsage from './token-usage'

export type AgentAtWork = {
  agents: number
  blocked: boolean
  end: Date
  start: Date
}

export type AgentSpan = {
  agent?: string
  approx?: boolean
  end: Date
  harness: string
  host?: string
  id: string
  item?: string
  kind: AgentSpanKind
  machine: daemon.MachineName
  model?: string
  name?: string
  outputTokens?: number
  parent?: string
  parentItem?: string
  phase?: tokenUsage.UsagePhase
  project?: string
  repo?: string
  runtime?: string
  session: string
  source: AgentSpanSource
  start: Date
  sub?: AgentSpanSub
  subagent?: string
  subagentType?: string
  tie?: AgentSpanTie
  turn?: number
  waitsOn?: string
}

export type AgentSpanAppend = {
  rows: AgentSpan[]
}

export type AgentSpanAppendResult = {
  accepted: number
  head: number
}

export type AgentSpanKind = string

export type AgentSpanPage = {
  more: boolean
  next: number
  spans: AgentSpan[]
}

export type AgentSpanReport = {
  end: Date
  harness: string
  host?: string
  kind: AgentSpanKind
  name: string
  session: string
  start: Date
  sub: AgentSpanSub
  subagent?: string
}

export type AgentSpanRowsPage = {
  more: boolean
  next: number
  rows: AgentSpan[]
}

export type AgentSpanSource = string

export type AgentSpanSub = string

export type AgentSpanTie = string

export type AgentSpanTieRequest = {
  agent?: string
  item?: event.Key
  session: string
  since?: Date
  untie?: boolean
  until?: Date
}

export type AgentSpanTieResult = {
  item?: string
  session: string
  spans: number
  usage: number
}

export type AgentTimeAgent = {
  first: Date
  item?: string
  last: Date
  model?: string
  phase: tokenUsage.UsagePhase
  session: string
  spans: number
  subagent?: string
  subagentType?: string
  time: AgentTimeSplit
}

export type AgentTimeItem = {
  activeMs: number
  aloneMs?: number
  first?: Date
  item: string
  last?: Date
  openMs: number
  tie?: AgentSpanTie
  time: AgentTimeSplit
  wallMs?: number
}

export type AgentTimePage = {
  activeMs: number
  agents: AgentTimeAgent[]
  approxMs?: number
  first?: Date
  idleMs: number
  items: AgentTimeItem[]
  key: string
  last?: Date
  longest: AgentSpan[]
  machine: AgentTimeSub[]
  openMs: number
  phases: AgentTimePhase[]
  remote: AgentTimeSub[]
  total: AgentTimeSplit
  waits: AgentTimeWaits
  wall?: AgentTimeWall
}

export type AgentTimePhase = {
  phase: tokenUsage.UsagePhase
  time: AgentTimeSplit
}

export type AgentTimeSplit = {
  machine: number
  model: number
  remote: number
  tool: number
  you: number
}

export type AgentTimeSub = {
  host?: string
  ms: number
  sub: AgentSpanSub
}

export type AgentTimeWaits = {
  approvals: AgentWaitStats
  questions: AgentWaitStats
  reviews?: AgentWaitStats
}

export type AgentTimeWall = {
  agentMs: number
  atWork: AgentAtWork[]
  blockedMs: number
  idleMs: number
  parallel: number
  time: AgentTimeSplit
  wallMs: number
}

export type AgentUntiedPage = {
  activeMs: number
  sessions: AgentUntiedSession[]
}

export type AgentUntiedSession = {
  activeMs: number
  agents: number
  first: Date
  harness: string
  last: Date
  machine: daemon.MachineName
  repo?: string
  session: string
  spans: number
  time: AgentTimeSplit
}

export type AgentWaitStats = {
  count: number
  longestMs: number
  longestName?: string
  medianMs: number
  totalMs: number
}

export type Date = string

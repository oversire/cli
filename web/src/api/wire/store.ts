// Generated from contract/schema/store.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as daemon from './daemon'
import type * as refs from './refs'
import type * as suggestion from './suggestion'

export type AIOutput = {
  at: Date
  body: Record<string, unknown>
  hash: string
  id: string
  kind: string
  subject: string
}

export type AccountPricing = {
  account: AgentAccountDefID
  card?: RateCardID
  discountPct?: number
  fee?: number
  kind: "subscription" | "card" | "none"
  period?: "monthly" | "yearly"
  renewDay?: number
  renewMonth?: number
  updatedAt: Date
  updatedBy?: string
  weighCard?: RateCardID
}

export type AgentAccountDef = {
  baseUrl?: string
  env: AgentEnvVar[]
  harness: string
  id: AgentAccountDefID
  importedFrom?: string
  label?: string
  login: AgentAccountLogin
  machines?: daemon.MachineName[]
  models?: Record<string, string>
  provider: AgentProvider
  region?: string
  secretKey?: string
  updatedAt: Date
  updatedBy?: string
}

export type AgentAccountDefID = string

export type AgentAccountLogin = "subscription" | "oauth" | "api_key"

export type AgentDef = {
  account?: AgentAccountDefID
  cli?: string
  command?: string
  effort?: string
  env: AgentEnvVar[]
  flags?: string[]
  mode?: AgentMode
  model?: string
  name: string
  runsOn?: daemon.MachineName[]
  updatedAt: Date
  updatedBy?: string
}

export type AgentEnvVar = {
  key: string
  secret: boolean
  value?: string
}

export type AgentLink = {
  at: Date
  key: string
  pane?: string
  workspace: refs.WorkspaceRef
}

export type AgentMode = "ask" | "plan" | "acceptEdits" | "skip"

export type AgentProvider = "anthropic" | "bedrock" | "vertex" | "openrouter" | "zai" | "openai" | "custom"

export type AreaCandidates = {
  at: Date
  clusters: GraphCluster[]
  hubs: GraphHub[]
  project: string
}

export type AreaCatalog = {
  areas: AreaDef[]
  project: string
  updatedAt: Date
}

export type AreaClaim = {
  areas: suggestion.Area[]
  at: Date
  blocked?: ClaimArea[]
  grown: ClaimArea[]
  id: string
  item: refs.ItemRef
}

export type AreaDef = {
  kind: suggestion.AreaKind
  name: suggestion.Area
  proposed?: boolean
  rules: AreaRule[]
}

export type AreaRule = {
  glob: string
  source: "user" | "learned" | "graph"
}

export type ChangedPaths = {
  at: Date
  id: string
  paths: string[]
  subject: refs.SubjectRef
}

export type ClaimArea = {
  area: suggestion.Area
  at: Date
  by?: refs.ItemRef
}

export type Date = string

export type GraphCluster = {
  globs: string[]
  name: suggestion.Area
}

export type GraphHub = {
  glob: string
  importers: number
}

export type IgnoredFailure = {
  at: Date
  id: string
}

export type ItemAreas = {
  areas: suggestion.Area[]
  id: string
  item: refs.ItemRef
  source: "user" | "suggestion"
  suggestion?: string
  updatedAt: Date
}

export type Note = {
  at: Date
  id: string
  subject: refs.SubjectRef
  text: string
}

export type Pin = {
  at: Date
  id: string
  subject: refs.SubjectRef
}

export type PlannerSettings = {
  holdLimit: number
  mode: string
  project: string
  sharedFeature: "serial" | "parallel"
  slots: number
  triggers?: string[]
  updatedAt: Date
}

export type QueueAutopilot = {
  agentsMay?: boolean
  ask?: {
    agent: string
    at: Date
    epic?: string
    keys?: string[]
    plans?: "auto" | "review"
    slots?: number
    state: "waits" | "confirmed" | "declined"
  }
  by?: string
  identifier: string
  mode: "on" | "off"
  pausedUntil?: Date
  plans?: "auto" | "review"
  project: string
  scope?: {
    epic?: string
    keys?: string[]
  }
  since?: Date
  updatedAt: Date
}

export type QueueAutopilotGlobal = {
  by?: string
  id: "all"
  pausedUntil?: Date
  spec?: string
  updatedAt: Date
}

export type QueueAutopilotItem = {
  key: string
  note?: string
  project: string
  run?: string
  startedAt: Date
  state: "running" | "waits" | "stopped" | "merged" | "skipped"
  step: "plan" | "ship" | "merge"
  stop?: string
  updatedAt: Date
}

export type QueueEntry = {
  added: Date
  condition: "slot" | "ciPassed" | "done" | "tonight"
  key: string
  runbook?: string
  source: "you" | "label" | "assignee"
  title: string
}

export type QueueLane = {
  entries: QueueEntry[]
  identifier: string
  pins?: string[]
  project: string
}

export type QueueLaneState = {
  error?: string
  lastStarted?: string
  project: string
  updatedAt: Date
}

export type QueueTrigger = {
  at: Date
  key: string
}

export type RateCard = {
  baseModel?: string
  discountPct?: number
  id: RateCardID
  name: string
  provider?: string
  rows: RateRow[]
  updatedAt: Date
  updatedBy?: string
}

export type RateCardID = string

export type RateRow = {
  cacheRead: number
  input: number
  model: string
  note?: string
  output: number
  validFrom: string
  write1h: number
  write5m: number
}

export type ReadMark = {
  id: string
  lookedAt?: Date
  readAt?: Date
}

export type SessionStatus = {
  at: Date
  byAI: boolean
  handled: "open" | "approved" | "held"
  id: string
  key: string
  message?: string
  partial?: string
  phase?: string
  read: string
  reply: {
    blockedBy: string[]
    done: string[]
    headline: string
    needsYou: {
      kind: string
      text: string
    }[]
    next: string[]
    nudge: string
    state: "working" | "done" | "unfinished" | "blocked" | "stuck"
  }
  screen?: string
  since?: Date
  snoozedUntil?: Date
  ticks: boolean[]
  told?: Date
  trigger: "turnEnd" | "idle" | "manual" | "decision"
}

export type Snooze = {
  id: string
  subject: refs.SubjectRef
  until: Date
}

export type StoreOp = {
  collection: string
  device: string
  hlc: string
  id: string
  op: "put" | "delete"
  record?: Record<string, unknown>
  schema: number
}

export type WorktreeBinding = {
  branch: string
  group: string
  key: string
  machine: daemon.MachineName
  mode: "own" | "parent"
  parent?: string
  root: string
  source: "create" | "intake" | "session" | "auto" | "link"
  updatedAt: Date
  updatedBy?: string
}

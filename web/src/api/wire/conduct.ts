// Generated from contract/schema/conduct.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as agentAccount from './agent-account'
import type * as daemon from './daemon'
import type * as event from './event'
import type * as pace from './pace'
import type * as review from './review'
import type * as store from './store'
import type * as tokenUsage from './token-usage'

export type ConductConductor = {
  account?: store.AgentAccountDefID
  harness?: Harness
  model?: string
  session?: string
}

export type ConductDiffer = {
  file: string
  why: string
}

export type ConductFinish = {
  at: Date
  begin?: boolean
  gate?: ConductGate
  main: Shas
  note?: string
  stopped?: boolean
}

export type ConductFinishMode = "merge" | "stop"

export type ConductForecast = {
  allowed: number
  done: Date
  medianSec: number
  remaining: number
  text: string
}

export type ConductGate = {
  at: Date
  gate: 2 | 3
  runs: ConductGateRun[]
  state: "passed" | "failed" | "skipped"
  trees: Shas
}

export type ConductGateRun = {
  cmd: string[]
  dir: Path
  failed: number
  passed: number
  repo: Repo
  state: "passed" | "failed" | "cached"
  verify?: string
}

export type ConductGates = {
  extra: string[]
  finish: ConductFinishMode
  merge: ConductMergeGate
}

export type ConductHeld = {
  account?: agentAccount.AgentAccountID
  key: review.Key
  until?: Date
  why: "slots" | "pace" | "paused"
}

export type ConductLaunched = {
  key: string
  machine: daemon.MachineName
  scope: ConductScope
  session?: string
}

export type ConductLogLine = {
  actor?: string
  actorType: event.ActorType
  at: Date
  key?: review.Key
  kind?: string
  text: string
}

export type ConductMerge = {
  at: Date
  commits: Shas
  conflicts: string[]
  gate?: ConductGate
  state: "merged" | "conflict" | "gateFailed"
}

export type ConductMergeGate = "touched" | "each" | "off"

export type ConductNext = {
  allowed: number
  done: boolean
  forecast?: ConductForecast
  held: ConductHeld[]
  paused: boolean
  run: RunID
  running: number
  slots: number
  start: ConductStartItem[]
  starting: review.Key[]
  stopped: boolean
  waits: number
}

export type ConductNextRequest = {
  external?: Record<string, review.Key[]>
  session?: string
}

export type ConductPreview = {
  account?: store.AgentAccountDefID
  agents: string[]
  allowed: number
  hold?: pace.PaceHold
  lines: string[]
  problems: string[]
  run: ConductRun
}

export type ConductReport = {
  commits: Shas
  differs: ConductDiffer[]
  note?: string
  open: string[]
  shots: number
  tests: ConductTest[]
  verdict: "done" | "blocked"
}

export type ConductRun = {
  agent?: string
  agentAccount?: store.AgentAccountDefID
  base: Shas
  branch: string
  conductor: ConductConductor
  ended?: Date
  files: Path
  finish?: ConductFinish
  forecast?: ConductForecast
  gates: ConductGates
  id: RunID
  log: ConductLogLine[]
  machine: daemon.MachineName
  reason?: string
  repos: Repo[]
  root: Path
  scope: ConductScope
  slots: number
  started: Date
  state: ConductState
  tickets: ConductWorker[]
  tokens?: tokenUsage.TokenCounts
  updated: Date
  workerMachines?: daemon.MachineName[]
  workers: ConductWorkerKind
  worktree: Path
}

export type ConductScope = {
  epic?: string
  item: string
  key?: review.Key
  kind: ConductScopeKind
  project: string
  shortId?: string
  title: string
}

export type ConductScopeKind = "epic" | "parent"

export type ConductStart = {
  agent?: string
  agentAccount?: store.AgentAccountDefID
  base?: Shas
  branch?: string
  conductor: ConductConductor
  dryRun?: boolean
  files?: Path
  gates: ConductGates
  launch?: boolean
  machine: daemon.MachineName
  repos: Repo[]
  root: Path
  scope: ConductScope
  slots: number
  tickets?: ConductWorker[]
  workerMachines?: daemon.MachineName[]
  workers: ConductWorkerKind
  worktree?: Path
}

export type ConductStartItem = {
  branch: string
  group: Path
  key: review.Key
  kind: ConductWorkerKind
  note?: string
  parent?: review.Key
  prompt?: Path
  repos: Repo[]
  title: string
}

export type ConductState = "running" | "paused" | "finishing" | "waiting" | "done" | "stopped"

export type ConductTest = {
  cmd: string
  failed: number
  passed: number
}

export type ConductWorker = {
  account?: store.AgentAccountDefID
  blockers: review.Key[]
  branch?: string
  external: review.Key[]
  group?: Path
  harness?: Harness
  key: review.Key
  kind: ConductWorkerKind
  machine?: daemon.MachineName
  merge?: ConductMerge
  merged?: Date
  model?: string
  note?: string
  parent?: review.Key
  report?: ConductReport
  reported?: Date
  repos: Repo[]
  root?: Path
  session?: string
  started?: Date
  state: ConductWorkerState
  subagent?: string
  title: string
  tokens?: tokenUsage.TokenCounts
  until?: Date
}

export type ConductWorkerKind = "subagent" | "session"

export type ConductWorkerPatch = {
  account?: store.AgentAccountDefID
  harness?: Harness
  kind?: ConductWorkerKind
  machine?: daemon.MachineName
  model?: string
  note?: string
  root?: Path
  session?: string
  state?: ConductWorkerState
  subagent?: string
  until?: Date
}

export type ConductWorkerState = "open" | "starting" | "working" | "parked" | "reported" | "blocked" | "merged" | "skipped"

export type Date = string

export type Harness = string

export type Path = string

export type Repo = string

export type RunID = string

export type Sha = string

export type Shas = Record<string, Sha>

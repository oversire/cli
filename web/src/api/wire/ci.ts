// Generated from contract/schema/ci.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type CIActionRequest = {
  agent?: string
  comment?: string
  environments?: string[]
  failedOnly?: boolean
  inputs?: Record<string, string>
  job?: string
  ref?: string
  repo: string
  run?: string
  workflow?: string
}

export type CIActionResult = {
  noop: boolean
  ok: boolean
  run?: CIRunView
  summary: string
  url?: string
}

export type CIBudget = {
  limit: number
  remaining: number
  resetAt: Date
}

export type CICheck = {
  app?: string
  completedAt?: string
  conclusion?: string
  kind: CICheckKind
  name: string
  startedAt?: string
  state: CICheckState
  url?: string
}

export type CICheckKind = "checkRun" | "status"

export type CICheckState = "pending" | "running" | "success" | "failure" | "cancelled" | "neutral" | "skipped"

export type CIChecksDoc = {
  checks: CICheck[]
  fetchedAt: Date
  final: boolean
  prs: number[]
  repo: string
  sha: string
}

export type CIExplainRequest = {
  agent?: string
  attempt?: number
  force?: boolean
  job?: string
  repo: string
}

export type CIExplanation = {
  at: Date
  attempt: number
  cause: string
  confidence: "low" | "medium" | "high"
  fix: string
  job?: string
  repo: string
  run: string
  source: "cache" | "ai"
}

export type CIFailureView = {
  job: string
  jobId: string
  logTail?: string[]
  messages: string[]
  step?: string
  url?: string
}

export type CIFailuresAnswer = {
  asOf: Date
  attempt: number
  degraded: boolean
  failures: CIFailureView[]
  repo: string
  run: string
  source: CISource
  stale: boolean
}

export type CIFrame = {
  event: "watches"
  type: "ci"
  watches: CIWatch[]
}

export type CIHistoryDoc = {
  day: string
  final: boolean
  repo: string
  runs: CIHistoryEntry[]
}

export type CIHistoryEntry = {
  jobs: CIJob[]
  run: CIRun
}

export type CIJob = {
  attempt?: number
  completedAt?: string
  conclusion?: string
  createdAt?: string
  id: string
  labels?: string[]
  name: string
  runnerName?: string
  startedAt?: string
  status?: string
  steps?: CIStep[]
  url?: string
}

export type CIJobsDoc = {
  attempt: number
  conclusion?: string
  event: string
  failures: CIFailureView[]
  fetchedAt: Date
  final: boolean
  headBranch: string
  headSha: string
  jobs: CIJob[]
  repo: string
  run: string
  status: CIRunStatus
  url: string
  workflow?: string
}

export type CILogView = {
  asOf: Date
  cached: boolean
  complete: boolean
  degraded: boolean
  jobId: string
  lines: string[]
  repo: string
  run?: string
  source: CISource
  stale: boolean
  truncated: boolean
}

export type CINotifyTarget = {
  harness?: string
  harnessSession?: string
  paneKey?: string
  session?: string
}

export type CIPRsDoc = {
  prs: CIPullRef[]
}

export type CIPullRef = {
  headRefName: string
  headSha?: string
  number: number
  url: string
}

export type CIRepoState = {
  capabilities: string[]
  ci: string
  polledAt?: Date
  repo: string
}

export type CIRollup = {
  asOf: Date
  checks: CICheck[]
  degraded: boolean
  done: boolean
  pr?: number
  ref: string
  repo: string
  rev: string
  runs: CIRunView[]
  sha?: string
  source: CISource
  stale: boolean
  state: CIRollupState
}

export type CIRollupState = "pending" | "running" | "success" | "failure" | "cancelled" | "none"

export type CIRun = {
  actorLogin?: string
  attempt?: number
  conclusion?: string
  createdAt: string
  displayTitle: string
  event: string
  headBranch: string
  headSha: string
  headTreeId?: string
  id: string
  name: string
  number: number
  startedAt?: string
  status: CIRunStatus
  updatedAt: string
  url: string
  workflowId?: string
  workflowName?: string
  workflowPath?: string
}

export type CIRunAnswer = {
  asOf: Date
  degraded: boolean
  run: CIRunView
  source: CISource
  stale: boolean
}

export type CIRunStatus = string

export type CIRunView = {
  attempt: number
  branch: string
  conclusion?: string
  durationS?: number
  etaS?: number
  event: string
  failures?: CIFailureView[]
  flaky?: boolean
  id: string
  ignored?: boolean
  item?: string
  jobs?: CIJob[]
  name: string
  number?: number
  repo?: string
  sha: string
  startedAt?: string
  status: CIRunStatus
  title?: string
  updatedAt: string
  url: string
  workflow?: string
}

export type CIRunsDoc = {
  runs: CIRun[]
}

export type CIRunsPage = {
  asOf: Date
  degraded: boolean
  repo: string
  runs: CIRunView[]
  source: CISource
  stale: boolean
}

export type CISource = "webhook" | "poll"

export type CIStateDoc = {
  asOf: Date
  budget?: CIBudget
  degraded: boolean
  repos: CIRepoState[]
  source: CISource
}

export type CIStep = {
  completedAt?: string
  conclusion?: string
  name: string
  startedAt?: string
  status?: string
}

export type CIWatch = {
  branch?: string
  createdAt?: Date
  expiresAt?: Date
  id?: string
  machine?: string
  pr?: number
  ref: string
  repo: string
  sha?: string
  ttl: number
}

export type CIWatchAnswer = {
  done: boolean
  notify?: "queued" | "done"
  rollup?: CIRollup
  watch?: CIWatch
}

export type CIWatchRequest = {
  notify?: CINotifyTarget
  ref: string
  repo: string
  ttl?: number
  until?: "job" | "run" | "all"
}

export type CIWorkflow = {
  id: string
  name: string
  path?: string
  state?: string
}

export type CIWorkflows = {
  asOf: Date
  degraded: boolean
  repo: string
  source: CISource
  stale: boolean
  workflows: CIWorkflow[]
}

export type Date = string

export type PullRow = {
  additions?: number
  author: string
  base: string
  body?: string
  deletions?: number
  draft: boolean
  head: string
  headSha?: string
  item?: string
  labels?: string[]
  mine: boolean
  number: number
  repo: string
  review?: string
  state: string
  title: string
  updatedAt: string
  url: string
}

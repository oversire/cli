// Generated from contract/schema/verify-run.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type Date = string

export type UnitState = {
  key: string
  name: string
  passAt?: Date
  passMachine?: string
  state: "run" | "cached" | "passed" | "failed" | "suspect"
}

export type VerifyAgain = {
  fresh?: boolean
  full?: boolean
}

export type VerifyAnswer = "ran" | "shared" | "cached"

export type VerifyClaim = {
  fresh?: boolean
  full?: boolean
  key: string
  machine: string
  repo: string
  tree?: string
}

export type VerifyClaimAnswer = {
  placement?: VerifyPlacement
  run?: VerifyRun
  state: "cached" | "running" | "claimed"
}

export type VerifyFrame = {
  run: VerifyRun
  type: "verify"
}

export type VerifyJobCover = {
  commands: string[]
  job: string
  workflow?: string
}

export type VerifyLoad = {
  installs?: string[]
  machine: string
  queued: number
  running: number
  slots: number
  takeRemote: boolean
  toolchains?: VerifyToolchain[]
  warm?: string[]
}

export type VerifyLog = {
  data: string
  done: boolean
  next: number
  run: string
  spans?: VerifySpan[]
}

export type VerifyMachine = {
  load?: VerifyLoad
  machine: string
  online: boolean
}

export type VerifyMachineSettings = {
  slots: number
  takeRemote: boolean
}

export type VerifyMachines = {
  machines: VerifyMachine[]
}

export type VerifyPlace = "heavy" | "all" | "none"

export type VerifyPlacement = {
  order: string[]
  place: VerifyPlace
  updatedAt?: Date
  updatedBy?: string
}

export type VerifyPlacementFrame = {
  placement: VerifyPlacement
  type: "verifyPlacement"
}

export type VerifyPushCheck = "warn" | "block" | "off"

export type VerifyPushCheckAnswer = {
  covered: boolean
  missing?: string[]
  mode: VerifyPushCheck
  runs?: string[]
}

export type VerifyRemote = {
  argv: string[]
  base?: string
  baseHead?: string
  env?: Record<string, string>
  files?: boolean
  fresh?: boolean
  head: string
  links?: VerifyRemoteLink[]
  path?: string
  prepare?: string
  run: VerifyRun
}

export type VerifyRemoteLink = {
  base?: string
  baseHead?: string
  files?: boolean
  head: string
  path: string
  repo: string
}

export type VerifyRepoSettings = {
  env?: string[]
  jobs: VerifyJobCover[]
  links?: string[]
  os?: ("mac" | "linux" | "windows")[]
  pins?: string[]
  prepare?: string
  pushCheck: VerifyPushCheck
  repo: string
  runOn?: string
  updatedAt?: Date
  wrappers?: string[]
}

export type VerifyRequest = {
  argv: string[]
  dir: string
  env?: Record<string, string>
  fresh?: boolean
  full?: boolean
  harness?: string
  item?: string
  session?: string
}

export type VerifyRun = {
  answers?: {
    cached: number
    ran: number
    shared: number
  }
  clean?: boolean
  command?: string
  dir?: string
  durationMs?: number
  endedAt?: Date
  envFault?: "prepare" | "toolchain" | "deps" | "tool" | "exit"
  exit?: number
  failedTests?: string[]
  fromDir?: string
  full: boolean
  head?: string
  id: string
  item?: string
  key: string
  machine: string
  path?: string
  queuedAt: Date
  reason?: string
  repo: string
  requester: string
  selection?: VerifySelection
  session?: string
  spans?: VerifySpan[]
  stall?: VerifyStall
  startedAt?: Date
  state: VerifyRunState
  tool: string
  toolchains?: VerifyToolchain[]
  tree?: string
  usualMs?: number
  waiters?: number
}

export type VerifyRunAnswer = {
  answer: VerifyAnswer
  run: VerifyRun
  waiter: string
}

export type VerifyRunState = "queued" | "running" | "passed" | "failed" | "cancelled" | "timedOut" | "error"

export type VerifyRunsPage = {
  next?: string
  runs: VerifyRun[]
}

export type VerifySelection = {
  argv?: string[]
  mode: "off" | "cached" | "some" | "all" | "full"
  reason?: string
  revision?: number
  runKey?: string
  suite?: string
  units?: UnitState[]
  unmapped?: number
}

export type VerifySpan = {
  durationMs?: number
  name: string
  startedAt?: Date
  state: "running" | "passed" | "cached" | "failed" | "skipped"
}

export type VerifyStall = {
  hint: string
  screenLocked?: boolean
  since: Date
}

export type VerifyStatus = {
  at: Date
  job: string
  machine?: string
  repo: string
  run: string
  sha: string
  state: "success"
  tree?: string
}

export type VerifyStatusesPage = {
  statuses: VerifyStatus[]
}

export type VerifyToolchain = {
  name: string
  source?: string
  version: string
}

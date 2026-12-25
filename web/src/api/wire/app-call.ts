// Generated from contract/schema/app-call.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type ActionArg = {
  enum?: string[]
  fields?: ActionArg[]
  help: string
  name: string
  required?: boolean
  secret?: boolean
  type: "string" | "int" | "bool" | "strings" | "object" | "objects"
}

export type ActionInfo = {
  appOnly?: string
  args: ActionArg[]
  command?: string
  help: string
  homeOnly?: boolean
  humanOnly?: boolean
  id: string
  kind: ActionKind
  title: string
}

export type ActionKind = "read" | "change" | "outward" | "settings"

export type ActionRequest = {
  agent?: string
  args: Record<string, unknown>
  command?: string
}

export type ActionsPage = {
  actions: ActionInfo[]
}

export type AppCall = {
  action: string
  agent?: string
  args: Record<string, unknown>
  client?: MemberCaller
  command?: string
  id: string
}

export type AppCallFrame = {
  call: AppCall
  type: "appCall"
}

export type AppCallResult = {
  data?: unknown
  id: string
  status: AppCallStatus
  summary: string
}

export type AppCallStatus = "ok" | "failed" | "notAllowed"

export type AutopilotOverview = {
  allPauseSpec?: string
  allPausedBy?: string
  allPausedUntil?: string
  here?: AutopilotStatus
  projects: ({
    busy?: number
    mergedToday?: number
    name?: string
    needsYou?: number
    pausedBy?: "project" | "all"
    project: string
    slots?: number
    state: "on" | "paused" | "off"
    until?: string
  })[]
}

export type AutopilotPreview = {
  allPausedUntil?: string
  forecastEnd?: string
  later?: number
  merge?: {
    base?: string
    method?: string
    mode: "local"
  }
  moreReady?: number
  name?: string
  order: ({
    critical?: boolean
    key: string
    place?: string
    run?: "plan-ship" | "ship"
    slack?: number
    unblocks?: number
  })[]
  plans?: "auto" | "review"
  project: string
  refusal?: string
  runbooks?: {
    plan?: {
      id: string
      name?: string
      steps?: number
    }
    ship?: {
      id: string
      name?: string
      steps?: number
    }
  }
  slots: number
  stops?: string[]
}

export type AutopilotStatus = {
  agentsMay?: boolean
  allPausedUntil?: string
  ask?: {
    agent: string
    at?: string
    state: "waits" | "confirmed" | "declined"
  }
  busy?: number
  forecastEnd?: string
  holds?: ({
    agents: string[]
    step: "plan" | "ship"
    until?: string
  })[]
  limited?: ({
    agent: string
    resetsAt?: string
    why?: "limit" | "ahead" | "reserve" | "failed"
  })[]
  mergedToday?: ({
    at?: string
    key: string
    took?: number
    what?: "code" | "plan+code"
  })[]
  name?: string
  needsYou?: ({
    key: string
    note?: string
    reason?: string
    step?: "plan" | "ship" | "merge"
  })[]
  next?: ({
    key: string
    run?: "plan-ship" | "ship"
    slack?: number
    why?: "critical" | "slack" | "pinned"
  })[]
  note?: string
  pausedBy?: "project" | "all"
  plans?: "auto" | "review"
  project: string
  ready?: number
  refusal?: string
  running?: ({
    agent?: string
    group?: string
    key: string
    position?: number
    runbook?: string
    since?: string
    step?: "plan" | "ship" | "merge"
    stepName?: string
    steps?: number
  })[]
  runsOn?: string
  scope?: {
    epic?: string
    keys?: string[]
  }
  since?: string
  slots: number
  state: "on" | "paused" | "off"
  until?: string
  waiting?: number
}

export type MemberCall = {
  action: string
  args: Record<string, unknown>
  cli?: {
    agent?: string
  }
  from: MemberCaller
  id: string
}

export type MemberCallFrame = {
  call: MemberCall
  type: "memberCall"
}

export type MemberCallRequest = {
  action: string
  args: Record<string, unknown>
}

export type MemberCaller = {
  device?: string
  machine: string
  name: string
}

export type ProjectLinks = {
  branchTemplate?: string
  github: string[]
  missing: string[]
  project: string
  root?: string
}

export type ProjectReview = {
  cleanup: boolean
  detected: string
  effective: "local" | "pr" | "unknown"
  landMerges?: boolean
  line: string
  merge: "squash" | "merge" | "rebase"
  mode: "auto" | "local" | "pr"
  project: string
  repos: {
    base?: string
    folder: string
    githubDefault?: string
    repo?: string
  }[]
  root?: string
  shipMerges: boolean
}

export type ProjectRunbooks = {
  agent?: string
  noSpec: "plan" | "hold"
  plan?: string
  project: string
  ship?: string
}

export type VendorAccountAddArgs = {
  provider: string
  replace?: boolean
  replacing?: string
  token?: string
  values: Record<string, string>
}

export type VendorAccountRow = {
  auth: string[]
  displayName: string
  error?: string
  id: string
  layer: string
  live?: string
  projects: string[]
  provider: string
  secret: "set" | "missing" | "gh"
  state: "ok" | "failed" | "checking" | "notChecked"
  user?: string
  values: Record<string, string>
}

export type VendorActionArgs = {
  vendor: string
}

export type VendorCLIRow = {
  accounts: string[]
  binary: string
  job?: "installing" | "removing"
  minVersion?: string
  ownVersion?: string
  path?: string
  projects: string[]
  provider: string
  source?: "oversire" | "path"
  state?: "ok" | "old" | "missing"
  vendor: string
  version?: string
}

export type VendorCatalog = {
  vendors: VendorKind[]
}

export type VendorChange = {
  action: "installed" | "updated" | "unchanged" | "removed"
  binary: string
  path?: string
  previous?: string
  release?: "trebi-catalog" | "github-release"
  vendor: string
  version?: string
}

export type VendorField = {
  choices?: string[]
  help?: string
  key: string
  kind: "text" | "secret" | "url" | "choice"
  label: string
  optional?: boolean
}

export type VendorKind = {
  auth: string[]
  fields: VendorField[]
  layer: "tracker" | "codeHost" | "ci"
  name: string
  provider: string
}

export type VendorRunArgs = {
  account?: string
  args: string[]
  cwd?: string
  project?: string
}

export type VendorRunOutput = {
  account: string
  exit: number
  ms: number
  stderr: string
  stdout: string
  timedOut?: boolean
  truncated?: boolean
  vendor: string
}

export type VendorSkillArgs = {
  vendor: string
}

export type VendorSkillOutput = {
  binary: string
  markdown: string
  path?: string
  reference: "skill" | "help" | "notInstalled"
  vendor: string
}

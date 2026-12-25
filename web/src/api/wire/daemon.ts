// Generated from contract/schema/daemon.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as actions from './actions'
import type * as agentAccount from './agent-account'
import type * as alerts from './alerts'
import type * as arbor from './arbor'
import type * as providerEvent from './provider-event'
import type * as refs from './refs'
import type * as store from './store'

export type AgentModel = {
  description?: string
  efforts?: string[]
  id: string
  isDefault: boolean
  name?: string
}

export type AgentModels = {
  agent: string
  models: AgentModel[]
  reason?: string
  source: string
}

export type AgentSecretKey = {
  agent: string
  key: string
  scope: string
  setAt: Date
}

export type AgentSecretList = {
  secrets: AgentSecretKey[]
}

export type AgentSecretResolve = {
  account?: store.AgentAccountDefID
  machine: MachineName
  order?: string
  refs: Record<string, actions.AgentSecretRef>
}

export type AgentSecretSet = {
  value: string
}

export type AgentSecretValues = {
  env: Record<string, string>
}

export type AppOpenRecord = {
  agent?: string
  at: Date
  command?: string
  result: "ok" | "timeout" | "failed"
  waitMs?: number
}

export type AppOpenRequest = {
  agent?: string
  command?: string
}

export type AppOpenSettings = {
  autoOpen: boolean
  via?: string
}

export type AppOpenState = {
  autoOpen: boolean
  canOpen: boolean
  connected: boolean
  last?: AppOpenRecord
  opening: boolean
}

export type CleanupLine = {
  detail: string
  folder?: string
  id: string
  kind: "pane" | "session" | "card" | "worktree" | "group" | "localBranch" | "remoteBranch" | "pr"
  machine?: MachineName
  removable: boolean
  safe: boolean
  title: string
  url?: string
  workspace?: string
}

export type DaemonAnswerResult = {
  code?: string
  message?: string
  result: "sent" | "alreadyAnswered" | "gone" | "error"
}

export type DaemonInfo = {
  alerts?: alerts.DaemonAlerts
  arbor?: arbor.ArborInfo
  contract: number
  device?: string
  features?: string[]
  group?: string
  harnesses: HarnessHooks[]
  home?: MachineName
  listen: {
    loopback: string
    tailscale?: string
    web?: string
  }
  machine: MachineName
  os?: string
  roles: DaemonRole[]
  runtimes: refs.ProviderID[]
  update?: UpdateStatus
  version: string
}

export type DaemonQuestion = {
  answerable: boolean
  askedAt: Date
  expiresAt?: Date
  harness: string
  id: string
  items: DaemonQuestionItem[]
  keepGoing?: KeepGoingPlan
  session: string
  source: "hook" | "screen" | "transcript" | "mail"
  terminal?: string
  via: "form" | "permission" | "turn" | "waiting" | "askReply"
}

export type DaemonQuestionItem = {
  allowsOther: boolean
  header?: string
  id: string
  kind: "single" | "multi" | "free" | "approve"
  options: {
    detail?: string
    label: string
  }[]
  text: string
  why?: string
}

export type DaemonQuestionsPage = {
  questions: DaemonQuestion[]
}

export type DaemonRepo = {
  folder: boolean
  id: string
  name: string
  path: string
  runtime: string
}

export type DaemonReposPage = {
  repos: DaemonRepo[]
}

export type DaemonRole = "serve" | "runner"

export type DaemonRuntime = {
  capabilities: string[]
  error?: string
  id: string
  installed: boolean
  name: string
  reachable: boolean
  stream?: RuntimeStream
  version?: string
}

export type DaemonRuntimesPage = {
  runtimes: DaemonRuntime[]
}

export type DaemonSession = {
  account?: agentAccount.AgentAccountID
  auto?: SessionAuto
  branch?: string
  cwd: string
  definedAccount?: store.AgentAccountDefID
  effort?: string
  harness: string
  harnessSession?: string
  id: string
  key?: string
  lastMessage?: string
  limit?: SessionLimit
  machine: MachineName
  model?: string
  overseer?: string
  profile?: string
  prompt?: string
  question?: string
  reason?: SessionReason
  repo?: string
  runtime: string
  sources: ("hook" | "orca" | "wire")[]
  startedAt?: Date
  state: SessionPhase
  stateSince: Date
  terminal?: string
  updatedAt: Date
  view?: SessionView
  workspace?: string
}

export type DaemonSessionsPage = {
  sessions: DaemonSession[]
}

export type DaemonTerminal = {
  id: string
  orphaned: boolean
  session?: string
  title: string
}

export type DaemonWorkspace = {
  branch?: string
  comment?: string
  id: string
  kind: "worktree" | "folder" | "main"
  lastActivity: Date
  liveTerminals: number
  name?: string
  path: string
  repo?: string
  runtime: string
  terminals?: DaemonTerminal[]
}

export type DaemonWorkspacesPage = {
  errors?: Record<string, string>
  workspaces: DaemonWorkspace[]
}

export type Date = string

export type DeviceCredential = {
  deviceId: string
  token: string
}

export type DeviceKind = "daemon" | "app" | "cli" | "web"

export type EventsPage = {
  events: providerEvent.ProviderEvent[]
  head: number
  more: boolean
  next: number
  truncated: boolean
}

export type Group = {
  cloud?: {
    account: string
    hub: string
  }
  devices: GroupDevice[]
  home: MachineName
  homeEpoch?: number
  id: string
  members: GroupMember[]
  name: string
  removed: {
    at: Date
    machine: MachineName
  }[]
  revoked: string[]
  version: number
}

export type GroupDevice = {
  deviceId: string
  issuedAt: Date
  issuedBy: MachineName
  kind: DeviceKind
  lastSeen?: Date
  machine: MachineName
  name: string
}

export type GroupInvite = {
  code: string
  expiresAt: Date
  via: MachineName
}

export type GroupMember = {
  addrs: string[]
  host: string
  joinedAt: Date
  lastSeen?: Date
  machine: MachineName
  port: number
  roles: DaemonRole[]
  version?: string
}

export type GroupWorktrees = {
  bindings: store.WorktreeBinding[]
  machines: {
    machine: MachineName
    offline?: boolean
    tooOld?: boolean
    worktrees: WorktreeInfo[]
  }[]
}

export type HarnessHooks = {
  exe?: string
  hooks: "installed" | "missing" | "untrusted" | "outdated" | "unsupported"
  lastCall?: Date
  name: string
  problem?: string
}

export type HookEnv = {
  oversireSession?: string
  paneKey?: string
  ppid?: number
  pwd?: string
  tabId?: string
  terminalHandle?: string
  worktreeId?: string
  worktreePath?: string
}

export type HookSettings = {
  ciRedirect: boolean
  verifyRedirect?: boolean
}

export type JoinPending = {
  confirm: string
  expiresAt: Date
  request: string
}

export type JoinRequest = {
  addrs?: string[]
  code?: string
  host: string
  kind: DeviceKind
  machine: MachineName
  nonce: string
  port?: number
  roles?: DaemonRole[]
}

export type JoinResult = {
  credential: DeviceCredential
  group: Group
  secret?: string
}

export type KeepGoingPlan = {
  answerAt?: Date
  inRow?: number
  limit?: number
  reason?: string
  reply?: string
  state: "planned" | "held" | "stopped" | "skipped"
}

export type Lease = {
  epoch: number
  holder: string
  holderName: string
  name: string
  reads?: "daemon"
  until: Date
}

export type LeaseRequest = {
  holder: string
  holderName: string
  take?: boolean
  ttlSeconds: number
}

export type MachineName = string

export type MachineSessions = {
  offline?: OfflineMachine[]
  sessions: SessionRow[]
}

export type NewSession = {
  agent?: string
  files?: string[]
  intake?: boolean
  machine?: string
  project: string
  prompt?: string
  title?: string
}

export type OfflineMachine = {
  lastSeen?: Date
  machine: MachineName
}

export type QuestionRow = {
  answerable: boolean
  askedAt: Date
  expiresAt?: Date
  harness: string
  id: string
  items: QuestionRowItem[]
  keepGoing?: KeepGoingPlan
  key: string | null
  machine: MachineName
  session: string
  state: "open" | "sending" | "answered" | "raced" | "gone"
  via: "form" | "permission" | "turn" | "waiting" | "askReply"
}

export type QuestionRowItem = {
  allowsOther: boolean
  details?: string[]
  header?: string
  id: string
  kind: "single" | "multi" | "free" | "approve"
  options: string[]
  text: string
  why?: string
}

export type QuestionView = {
  answerable: boolean
  askedAt: Date
  dismissed: boolean
  expiresAt?: Date
  harness: string
  id: string
  items: DaemonQuestionItem[]
  keepGoing?: KeepGoingPlan
  session: string
  source: "hook" | "screen" | "transcript" | "mail"
  state: "open" | "sending" | "answered" | "raced" | "gone"
  terminal?: string
  via: "form" | "permission" | "turn" | "waiting" | "askReply"
}

export type RuntimeAgent = {
  default: boolean
  id: string
  name: string
}

export type RuntimeAgentsPage = {
  agents: RuntimeAgent[]
  reason?: string
  runtime: string
}

export type RuntimePair = {
  link: string
}

export type RuntimeStream = {
  pairable?: boolean
  paired?: boolean
  reason?: string
  state: "live" | "pairing" | "textOnly"
}

export type SessionAsk = {
  readOnly?: boolean
  text: string
  timeoutSec?: number
}

export type SessionAskReply = {
  error?: string
  message?: string
  reply?: string
  screenTail?: string
  turnEndedAt?: Date
}

export type SessionAuto = {
  allowed?: number
  answered?: number
  inRow?: number
  keepGoing: boolean
}

export type SessionHandover = {
  view: SessionView
}

export type SessionLimit = {
  cap: number
  code?: string
  inRow: number
  message?: string
  provider?: string
  resetsAt?: Date
  resume: "planned" | "unknownReset" | "outOfRange" | "off" | "stopped" | "sent" | "failed"
  resumeAt?: Date
}

export type SessionMachine = {
  id: MachineName
  name: string
  online: boolean
}

export type SessionOptions = {
  agents: string[]
  intake: boolean
  machine: MachineName
  machines: SessionMachine[]
  maxBytes: number
  projects: SessionProject[]
}

export type SessionPhase = "starting" | "working" | "waiting" | "done" | "failed" | "limited"

export type SessionProject = {
  agent: string
  folder?: string
  intake: boolean
  key: string
  name: string
}

export type SessionReason = "question" | "permission" | "turnEnd" | "interrupted" | "error" | "monitoring"

export type SessionRow = {
  account?: agentAccount.AgentAccountID
  agent: string
  auto?: SessionAuto
  branch?: string
  id: string
  key?: string
  kind?: string
  limit?: SessionLimit
  local: boolean
  machine: MachineName
  message?: string
  repo?: string
  runtime: string
  since: Date
  state: string
  title?: string
  view?: SessionView
  workspace?: string
}

export type SessionSummary = {
  at: Date
  decisions: string[]
  done: string[]
  files: string[]
  questions: string[]
}

export type SessionView = "chat" | "terminal"

export type StateOwner = {
  owner: "daemon" | "app" | "none"
  text?: string
}

export type UpdateStatus = {
  checkedAt: Date
  error?: string
  fix?: string
  installed?: string
  latest?: string
}

export type VendorAccountRefusal = {
  account: refs.AccountID
  reason: "needsToken" | "noTokenAllowed"
}

export type VendorAccountSecret = {
  account: refs.AccountID
  token?: string
  values: Record<string, string>
}

export type VendorAccountsSync = {
  accounts: VendorAccountSecret[]
  projects?: VendorProjectLink[]
}

export type VendorAccountsSyncResult = {
  accounts: number
  refused: VendorAccountRefusal[]
}

export type VendorProjectLink = {
  account: refs.AccountID
  identifier: string
}

export type WorkspaceFile = {
  data: string
  name: string
}

export type WorkspaceFiles = {
  files: WorkspaceFile[]
}

export type WorkspaceFilesResult = {
  paths: string[]
}

export type WorkspaceRemoval = {
  warning?: string
}

export type WorkspaceRemove = {
  force: boolean
  runHooks: boolean
  runtime: string
}

export type WorktreeBindingsPage = {
  bindings: store.WorktreeBinding[]
}

export type WorktreeGuess = {
  from: "cwd" | "branch" | "prompt"
  key: string
}

export type WorktreeInfo = {
  ahead: number
  base: string
  branch: string
  guess?: WorktreeGuess
  path: string
  repo: string
  session?: string
  uncommitted: number
}

export type WorktreesPage = {
  at: Date
  worktrees: WorktreeInfo[]
}

// Generated from contract/schema/agent-account.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as daemon from './daemon'
import type * as store from './store'

export type AgentAccount = {
  defined?: store.AgentAccountDefID
  error?: AgentAccountError
  harness: string
  id: AgentAccountID
  level: AgentLimitLevel
  limits?: AgentLimits
  login: AgentLogin
  machines: daemon.MachineName[]
  origins: AgentAccountOrigin[]
  plan?: string
  readAt: Date
  source: AgentAccountSource
}

export type AgentAccountAck = {
  account: AgentAccountID
  at: Date
  by: string
  level: "warn" | "high" | "reached"
  resetsAt?: Date
  window: WindowRef
}

export type AgentAccountAckRequest = {
  account?: AgentAccountID
  agent?: string
  level?: "warn" | "high" | "reached"
  undo?: boolean
  via?: string
  window?: WindowRef
}

export type AgentAccountAckResult = {
  acks: AgentAccountAck[]
}

export type AgentAccountCheck = {
  account: store.AgentAccountDefID
  at: Date
  error?: AgentAccountError
  machine: daemon.MachineName
  observed?: AgentAccount
  ok: boolean
}

export type AgentAccountCheckRequest = {
  machine?: daemon.MachineName
}

export type AgentAccountError = {
  code: "unsupported" | "unavailable" | "failed"
  message?: string
}

export type AgentAccountID = string

export type AgentAccountImportPlan = {
  scripts: ImportScript[]
}

export type AgentAccountImportRequest = {
  agentNames?: Record<string, string>
  agents?: boolean
  dryRun: boolean
  from?: string[]
  names?: Record<string, store.AgentAccountDefID>
}

export type AgentAccountImportResult = {
  accounts: store.AgentAccountDefID[]
  agents: string[]
  failed: {
    error: string
    script: string
  }[]
  plan: AgentAccountImportPlan
  secrets: string[]
}

export type AgentAccountOrigin = ({
  agent?: string
  home?: string
  key?: string
  kind: "login" | "secret"
  machine?: daemon.MachineName
  scope?: string
}) & ({
  kind?: "login"
} | {
  kind?: "secret"
})

export type AgentAccountReport = {
  accounts: AgentAccount[]
  at: Date
  machine: daemon.MachineName
}

export type AgentAccountSource = "session" | "probe" | "event"

export type AgentAccountView = {
  agents: string[]
  def: store.AgentAccountDef
  env: AgentEnvPreview[]
  observed: AgentAccountID[]
  secrets: daemon.AgentSecretKey[]
}

export type AgentAccountsPage = {
  accounts: AgentAccount[]
  acks: AgentAccountAck[]
  defined?: AgentAccountView[]
  home?: daemon.MachineName
  levels: AgentLimitLevels
}

export type AgentEnvPreview = {
  from: "account" | "provider" | "models" | "login"
  key: string
  secret: boolean
  value?: string
}

export type AgentLimitLevel = "ok" | "warn" | "high" | "reached" | "unknown"

export type AgentLimitLevels = {
  highAt: number
  via?: string
  warnAt: number
}

export type AgentLimitWindow = {
  below?: number
  fullAt?: Date
  key: AgentLimitWindowKey
  level: AgentLimitLevel
  minutes: number
  resetsAt?: Date
  scope?: string
  usedPercent: number
}

export type AgentLimitWindowKey = "five_hour" | "daily" | "weekly" | "monthly" | "custom"

export type AgentLimits = {
  rejected: boolean
  windows: AgentLimitWindow[]
}

export type AgentLogin = "subscription" | "api_key" | "token" | "unknown"

export type Date = string

export type ImportScript = {
  account: store.AgentAccountDefID
  agent?: string
  baseUrl?: string
  envKeys: string[]
  exists: boolean
  login: store.AgentAccountLogin
  models?: Record<string, string>
  path: string
  provider: store.AgentProvider
  script: string
  secretEnvKeys: string[]
  secretKey?: string
  skipped?: string
  usedBy: string[]
}

export type WindowRef = string

// Generated from contract/schema/pace.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as agentAccount from './agent-account'
import type * as daemon from './daemon'
import type * as store from './store'

export type Date = string

export type PaceAccountSetting = {
  account: agentAccount.AgentAccountID
  off?: boolean
  reserve?: PaceReserve
}

export type PaceApplies = {
  autopilot: boolean
  delegated: boolean
  runs: boolean
}

export type PaceHold = {
  account: agentAccount.AgentAccountID
  harness?: string
  state: PaceLevel
  text: string
  until?: Date
  window?: agentAccount.WindowRef
}

export type PaceLevel = "on_pace" | "ahead" | "at_reserve" | "off" | "unread" | "failed"

export type PacePage = {
  accounts: PaceState[]
  at: Date
  home?: daemon.MachineName
  settings: PaceSettings
}

export type PaceReserve = {
  fiveHour: number
  month: number
  week: number
}

export type PaceSettings = {
  accounts?: PaceAccountSetting[]
  applies: PaceApplies
  atReserve: "park" | "hold"
  margin: number
  on: boolean
  reserve: PaceReserve
  revision: number
  updatedAt?: Date
  updatedBy?: string
  via?: string
  wake: "pace" | "reset"
}

export type PaceState = {
  account: agentAccount.AgentAccountID
  defined?: store.AgentAccountDefID
  harness: string
  headroom: number
  line: number
  machines: daemon.MachineName[]
  override: "follow" | "off" | "custom"
  plan?: string
  reserve: PaceReserve
  since?: Date
  state: PaceLevel
  until?: Date
  used: number
  wakeAt?: Date
  windows: PaceWindow[]
  worst?: agentAccount.WindowRef
}

export type PaceWindow = {
  headroom: number
  line: number
  minutes: number
  ref: agentAccount.WindowRef
  reserve: number
  reserveAt?: Date
  resetsAt?: Date
  state: PaceLevel
  until?: Date
  used: number
}

export type PaceWork = "run" | "autopilot" | "delegated"

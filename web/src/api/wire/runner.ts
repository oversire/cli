// Generated from contract/schema/runner.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as refs from './refs'
import type * as store from './store'
import type * as workOrder from './work-order'

export type AllowSummary = {
  agents: string[]
  repos: number
  runtimes: refs.ProviderID[]
}

export type RunnerMessage = {
  allow?: AllowSummary
  contract: number
  os?: string
  runtimes: refs.ProviderID[]
  type: "hello"
  version: string
} | {
  order: string
  type: "ack"
} | {
  order: string
  result?: workOrder.WorkOrderResult
  state: "done" | "failed" | "expired"
  type: "result"
} | {
  session: workOrder.RunnerSession
  type: "session"
} | {
  order: string
  paths: store.ChangedPaths
  type: "paths"
} | {
  contract: number
  device: string
  type: "welcome"
} | {
  contracts: number[]
  reason: string
  type: "refused"
} | {
  order: workOrder.WorkOrder
  type: "order"
} | {
  type: "update"
  version: string
}

export type RunnerState = {
  allow?: AllowSummary
  contract: number
  device: string
  lastSeen: string
  online: boolean
  os?: string
  runtimes: refs.ProviderID[]
  version: string
}

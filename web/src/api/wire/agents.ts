// Generated from contract/schema/agents.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as agentAccount from './agent-account'
import type * as daemon from './daemon'
import type * as store from './store'

export type AgentList = {
  agents: AgentView[]
}

export type AgentTestRequest = {
  machine?: daemon.MachineName
  prompt?: string
}

export type AgentTestResult = {
  account?: store.AgentAccountDefID
  agent: string
  error?: string
  machine: daemon.MachineName
  model?: string
  ms: number
  observed?: agentAccount.AgentAccountID
  ok: boolean
  text?: string
}

export type AgentView = {
  accountLabel?: string
  command: string
  def: store.AgentDef
  usedBy: string[]
}

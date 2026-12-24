// Generated from contract/schema/runbook.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as actions from './actions'
import type * as daemon from './daemon'
import type * as refs from './refs'
import type * as store from './store'

export type AgentLaunch = {
  cli: string
  command?: string
  definedAccount?: store.AgentAccountDefID
  effort?: string
  env?: actions.LaunchEnv
  envSecrets?: actions.LaunchEnvSecrets
  mode?: store.AgentMode
  model?: string
  profile: string
  runtimeAgent?: string
}

export type Date = string

export type LaunchTab = {
  key: string
  title: string
}

export type Review = {
  fix: StepID
  rounds: number
}

export type RunID = string

export type RunState = "running" | "gate" | "paused" | "done" | "failed" | "stopped"

export type Runbook = {
  id: StepID
  name: string
  steps: RunbookStep[]
}

export type RunbookRun = {
  agents: Record<string, AgentLaunch>
  current?: StepID
  id: RunID
  item: refs.ItemRef
  machine: daemon.MachineName
  notes?: string
  origin?: string
  place?: "tab" | "workspace"
  reason?: string
  repo: string
  runbook: Runbook
  runtime: string
  started: Date
  state: RunState
  steps: StepRun[]
  tab?: LaunchTab
  title?: string
  updated: Date
  workDir?: string
}

export type RunbookStart = {
  agents: Record<string, AgentLaunch>
  item: refs.ItemRef
  notes?: string
  origin?: string
  place?: "tab" | "workspace"
  repo: string
  runbook: Runbook
  runtime?: string
  startAt?: StepID
  tab?: LaunchTab
  title?: string
  workDir?: string
}

export type RunbookStep = {
  agent: string
  id: StepID
  name: string
  pauseBefore?: boolean
  prompt: string
  review?: Review
}

export type StepDone = {
  note?: string
  verdict: Verdict
}

export type StepID = string

export type StepPatch = {
  agent?: string
  launch?: AgentLaunch
  prompt?: string
}

export type StepRun = {
  daemonSession?: string
  ended?: Date
  note?: string
  round: number
  session?: refs.SessionRef
  started?: Date
  state: StepState
  step: StepID
  terminal?: string
}

export type StepState = "waits" | "starting" | "working" | "asks" | "pass" | "gaps" | "done" | "skipped" | "blocked" | "ended" | "failed"

export type Verdict = "pass" | "gaps" | "done" | "skipped" | "blocked"

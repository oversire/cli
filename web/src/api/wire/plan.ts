// Generated from contract/schema/plan.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as appCall from './app-call'

export type PlanEpic = {
  done: number
  due?: string
  id: string
  late: number
  name: string
  total: number
}

export type PlanExternal = {
  key: string
  project: string
  state: string
  title: string
}

export type PlanItem = {
  blockers: string[]
  critical: boolean
  days: number
  dependents: string[]
  end?: string
  epic: string
  external: string[]
  key: string
  noSpec: boolean
  planning: boolean
  slack?: number
  start?: string
  started: boolean
  state: "done" | "working" | "input" | "waits" | "nospec" | "ready"
  title: string
  url?: string
}

export type PlanLink = {
  from: string
  to: string
}

export type PlanRelations = {
  failed: number
  loaded: number
  total: number
}

export type ProjectPlan = {
  edges: PlanLink[]
  end: string
  epics: PlanEpic[]
  external: PlanExternal[]
  items: PlanItem[]
  project: string
  relations: PlanRelations
  start: string
}

export type QueueItem = {
  key: string
  title: string
}

export type QueueMerged = {
  at?: string
  key: string
  title: string
  what?: string
}

export type QueueNeed = {
  key: string
  note?: string
  reason: string
  step?: string
  title: string
}

export type QueueOrderRow = {
  hold?: string
  key: string
  slack?: number
  title: string
  unblocks: number
  why: string
}

export type QueuePlanChange = {
  createdAt: string
  id: string
  lines: QueuePlanLine[]
  overlaps?: string
}

export type QueuePlanLine = {
  index: number
  reason: string
  text: string
}

export type QueueProject = {
  autopilot: appCall.AutopilotStatus
  key: string
  lane: QueueViewLane
  merged: QueueMerged[]
  name: string
  needs: QueueNeed[]
  order: QueueOrderRow[]
  planError?: string
  slots: number
  suggestions: QueuePlanChange[]
}

export type QueueView = {
  pausedUntil?: string
  projects: QueueProject[]
}

export type QueueViewEntry = {
  held?: boolean
  key: string
  pinned: boolean
  title: string
  waits?: string
  why: string
}

export type QueueViewLane = {
  afterPlan: string
  entries: QueueViewEntry[]
  error?: string
  pins: string[]
  running: QueueItem[]
  startWhen: string
}

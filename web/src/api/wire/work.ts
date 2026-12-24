// Generated from contract/schema/work.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type CatchConfirm = {
  id: string
}

export type CatchCounts = {
  ciFails: number
  ciFixed: number
  commits: number
  merges: number
  questions: number
  releases: number
}

export type CatchLine = {
  at?: string
  ids: string[]
  mark: CatchMark
  reason?: string
  text: string
}

export type CatchMark = string

export type CatchNow = {
  action?: string
  key: string
  mark: CatchMark
  since: string
  text: string
}

export type CatchPending = {
  event?: string
  id?: string
  key?: string
  kind: string
  reason?: string
  text: string
  yours: boolean
}

export type CatchRecap = {
  at: string
  decided: CatchLine[]
  lines: CatchLine[]
}

export type CatchRow = {
  at?: string
  key: string
  mark: CatchMark
  note: string
  ships: string[]
  title: string
}

export type CatchStatus = {
  at: string
  byAI: boolean
  handled: string
  headline: string
  state: string
  steps: CatchStep[]
}

export type CatchStep = {
  kind: string
  text: string
}

export type CatchUp = {
  board: CatchRow[]
  counts: CatchCounts
  decided: CatchLine[]
  folded: boolean
  lastWords?: CatchWords
  lines: CatchLine[]
  now?: CatchNow
  pending: CatchPending[]
  recap?: CatchRecap
  since?: string
  status?: CatchStatus
}

export type CatchWords = {
  at: string
  key: string
  kind: string
  text: string
}

export type NeedsAct = {
  ask?: string
  body?: Record<string, unknown>
  label: string
  path?: string
}

export type NeedsKind = string

export type NeedsList = {
  rows: NeedsRow[]
  waiting: number
  working: number
}

export type NeedsRow = {
  acts: NeedsAct[]
  at: string
  detail?: string
  id: string
  key: string
  kind: NeedsKind
  page: string
  reason: string
  title: string
  watched?: boolean
}

export type NeedsSnooze = {
  hours?: number
  id: string
}

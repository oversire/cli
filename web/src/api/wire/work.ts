// Generated from contract/schema/work.json by "go test ./web -run TestWireTypes -update". Do not edit.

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

// Generated from contract/schema/intake.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as work from './work'

export type AskedSession = {
  id: string
  question?: string
}

export type EnhanceChange = {
  id: string
  kind: "description" | "priority" | "label" | "relation" | "duplicate"
  old?: string
  reason?: string
  relation?: string
  title?: string
  value: string
}

export type EnhanceResult = {
  description: string
  findings: string[]
  labels: string[]
  priority?: string
  relations: {
    key: string
    kind: string
    reason?: string
  }[]
  verdict: string
}

export type EnhanceView = {
  at: string
  changes: EnhanceChange[]
  error?: string
  intake?: string
  original: string
  project: string
  queue?: boolean
  reply?: string
  result?: EnhanceResult
  session?: AskedSession
  state: "running" | "ready" | "failed" | "applied"
  target: string
  title: string
}

export type IntakeList = {
  items: IntakeRow[]
  total: number
}

export type IntakeRow = {
  attachments?: work.ItemAttachment[]
  author?: string
  body?: string
  createdAt: string
  enhance?: string
  id: string
  images?: Record<string, string>
  key?: string
  labels?: string[]
  priority?: string
  project: string
  session?: string
  snoozedUntil?: string
  source?: string
  status: "pending" | "snoozed"
  title: string
  tracker: string
  url?: string
  workItemId: string
}

// Generated from contract/schema/intake.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as work from './work'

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

// Generated from contract/schema/jobs.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as refs from './refs'

export type Date = string

export type EventFilter = {
  actions?: string[]
  kinds?: string[]
  providers?: refs.ProviderID[]
}

export type Job = {
  autonomy: "suggest"
  enabled: boolean
  id: string
  kind: string
  lastRun?: string
  scope: refs.SubjectRef[]
  trigger: JobTrigger
}

export type JobOutcome = "running" | "suggested" | "nothing" | "skipped" | "capped" | "failed"

export type JobRun = {
  endedAt?: Date
  error?: string
  id: string
  job: string
  outcome: JobOutcome
  startedAt: Date
  suggestions?: string[]
  usage: string[]
}

export type JobTrigger = {
  cron: string
  type: "schedule"
} | {
  filter: EventFilter
  type: "event"
} | {
  type: "manual"
}

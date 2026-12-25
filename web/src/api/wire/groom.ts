// Generated from contract/schema/groom.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as intake from './intake'

export type GroomKind = string

export type GroomProposal = {
  confidence: "sure" | "maybe"
  description?: string
  evidence?: string[]
  keep?: string
  keys: string[]
  kind: GroomKind
  parent?: string
  reason: string
  relation?: GroomRelation
  title?: string
}

export type GroomRelation = {
  key: string
  kind: string
}

export type GroomResult = {
  findings?: string[]
  proposals: GroomProposal[]
  skipped?: string[]
}

export type GroomReview = {
  at: string
  error?: string
  intake: Record<string, {
    author?: string
    createdAt: string
    id: string
    name: string
    priority?: string
    snoozedUntil?: string
    source?: string
    status?: string
    workItemId: string
  }>
  keys: string[]
  open: number
  reply?: string
  result?: GroomResult
  rounds: number
  scope: "intake" | "all"
  skipped: string[]
  state?: string
  worked: number
}

export type GroomView = {
  labels: string[]
  last?: {
    at: string
    changed: string[]
  }
  project?: string
  projects: {
    intake: boolean
    key: string
    name: string
    state?: string
  }[]
  review?: GroomReview
  scope?: {
    backlog: number
    intake: number
    max: number
    skipped: string[]
  }
  session?: intake.AskedSession
}

// Generated from contract/schema/approvals.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as event from './event'

export type AfterLimitSettings = {
  cap: 1 | 3 | 5
  on: boolean
  text: string
  waitSec: 30 | 60 | 300
}

export type ApprovalActivity = {
  answered?: number
  counts: Record<string, number>
  recent: event.Event[]
  since: Date
}

export type ApprovalRule = "worktreeBash" | "worktreeEdits" | "testsBuilds" | "allBash"

export type ApprovalSettings = {
  afterLimit?: AfterLimitSettings
  alwaysAsk: {
    deleteWork: boolean
    deploy: boolean
    merge: boolean
    push: boolean
    secrets: boolean
    system: boolean
  }
  autoApprove: boolean
  keepGoing: {
    afterSec: 0 | 120 | 300 | 600
    limit: 0 | 1 | 3 | 5
    on: boolean
    reply: string
  }
  revision: number
  rules: {
    allBash: boolean
    testsBuilds: boolean
    worktreeBash: boolean
    worktreeEdits: boolean
  }
  updatedAt?: Date
  updatedBy?: string
}

export type AskGroup = "push" | "deploy" | "merge" | "deleteWork" | "system" | "secrets"

export type Date = string

export type KeepGoingSwitch = {
  on: boolean
}

// Generated from contract/schema/verify-finding.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type Date = string

export type VerifyEvidence = {
  count: number
  minutes?: number
  note?: string
  runs?: {
    at?: Date
    attempt?: number
    id?: string
    minutes?: number
    number?: number
    url: string
  }[]
}

export type VerifyFinding = {
  aiAt?: Date
  aiModel?: string
  changedAt?: Date
  changedBy?: "detector" | "human" | "agent"
  detector: string
  diff?: string
  evidence: VerifyEvidence
  fix?: VerifyFixKind
  fixShape?: VerifyFixShape
  id: string
  item?: string
  lastSeen?: Date
  minutes30d?: number
  openedAt: Date
  pr?: string
  prompt?: string
  rank?: number
  reason?: string
  repo: string
  rule?: string
  run?: string
  session?: string
  severity: VerifySeverity
  state: VerifyFindingState
  steps?: string[]
  subject?: string
  title: string
  until?: Date
  waitsFor?: "verify"
  why?: string
  workflow?: string
}

export type VerifyFindingFrame = {
  finding: VerifyFinding
  type: "verifyFinding"
}

export type VerifyFindingPatch = {
  item?: string
  pr?: string
  reason?: string
  run?: string
  session?: string
  state: VerifyFindingState
  until?: Date
}

export type VerifyFindingState = "new" | "open" | "inProgress" | "fixed" | "ignored"

export type VerifyFindingsPage = {
  counts?: Record<string, number>
  findings: VerifyFinding[]
  lastRun?: Date
  next?: string
}

export type VerifyFixKind = "workOrder" | "item" | "mapChange"

export type VerifyFixShape = "timeout" | "concurrency" | "cache" | "guard" | "other"

export type VerifySeverity = "high" | "medium" | "low"

// Generated from contract/schema/verify-findings-ai.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as verifyFinding from './verify-finding'

export type Date = string

export type VerifyFindingAI = {
  diff?: string
  fix: verifyFinding.VerifyFixKind
  fixShape?: verifyFinding.VerifyFixShape
  id: string
  rank: number
  steps?: string[]
  why: string
}

export type VerifyFindingsAI = {
  at: Date
  findings: VerifyFindingAI[]
  model?: string
  note?: {
    period: VerifyNotePeriod
    text: string
  }
  week: Week
}

export type VerifyFindingsAIResult = {
  updated: number
}

export type VerifyNote = {
  at: Date
  model?: string
  since?: Date
  text: string
  until?: Date
  week: Week
}

export type VerifyNotePeriod = {
  since: Date
  until: Date
}

export type Week = string

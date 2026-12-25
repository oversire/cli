// Generated from contract/schema/work-order.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as actions from './actions'
import type * as daemon from './daemon'
import type * as refs from './refs'
import type * as sessionDigest from './session-digest'
import type * as suggestion from './suggestion'

export type Date = string

export type HistoryPayload = {
  budget?: sessionDigest.HistoryBudget
  session: refs.SessionRef
}

export type PermissionAnswer = {
  allow: boolean
  id: string
}

export type PermissionPrompt = {
  expiresAt: Date
  id: string
  text: string
  tool: string
}

export type ReadPayload = {
  lines: number
  scrollback?: boolean
  session: refs.SessionRef
}

export type RunnerAnswer = {
  id: string
  items: {
    choices: string[]
    id: string
    other?: string
  }[]
  note?: string
}

export type RunnerQuestion = {
  askedAt: Date
  id: string
  items: RunnerQuestionItem[]
  round: number
}

export type RunnerQuestionItem = {
  allowsOther: boolean
  header?: string
  id: string
  kind: "single" | "multi" | "free"
  options: {
    detail?: string
    label: string
  }[]
  text: string
  why?: string
}

export type RunnerSession = {
  agent: string
  branch?: string
  error?: string
  id: string
  item?: refs.ItemRef
  order: string
  permission?: PermissionPrompt
  question?: RunnerQuestion
  repo: string
  runner: string
  session: refs.SessionRef
  startedAt: Date
  state: RunnerSessionState
  summary?: string
  updatedAt: Date
  view?: daemon.SessionView
}

export type RunnerSessionState = "queued" | "starting" | "working" | "waitingInput" | "waitingPermission" | "done" | "failed"

export type SendPayload = {
  answer?: RunnerAnswer
  origin?: "user" | "overseer"
  permission?: PermissionAnswer
  session: refs.SessionRef
  text: string
}

export type SessionOrder = {
  op: "sessionStart"
  payload: actions.LaunchRequest
} | {
  op: "sessionStop"
  payload: SessionPayload
} | {
  op: "sessionRead"
  payload: ReadPayload
} | {
  op: "sessionSend"
  payload: SendPayload
} | {
  op: "sessionHistory"
  payload: HistoryPayload
}

export type SessionPayload = {
  session: refs.SessionRef
}

export type WorkOrder = ({
  createdAt: Date
  expiresAt: Date
  hold?: WorkOrderHold
  id: string
  op: "sessionStart" | "sessionStop" | "sessionRead" | "sessionSend" | "sessionHistory"
  payload: Record<string, unknown>
  result?: WorkOrderResult
  runner: string
  runtime: refs.ProviderID
  state: WorkOrderState
  suggestion: string
}) & SessionOrder

export type WorkOrderDraft = ({
  op: "sessionStart" | "sessionStop" | "sessionRead" | "sessionSend" | "sessionHistory"
  payload: Record<string, unknown>
  runner?: string
  runtime: refs.ProviderID
}) & SessionOrder

export type WorkOrderHold = {
  areas: suggestion.Area[]
  blockers: refs.ItemRef[]
  since: Date
}

export type WorkOrderResult = {
  digest?: sessionDigest.SessionDigest
  error?: string
  lines?: string[]
  note?: string
  paneKey?: string
  reused?: boolean
  session?: refs.SessionRef
  turnStarted?: boolean
}

export type WorkOrderState = "held" | "queued" | "sent" | "acked" | "done" | "failed" | "expired"

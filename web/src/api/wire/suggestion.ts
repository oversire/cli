// Generated from contract/schema/suggestion.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as actions from './actions'
import type * as memory from './memory'
import type * as refs from './refs'
import type * as workOrder from './work-order'

export type Area = string

export type AreaKind = string

export type AreaLine = {
  add: Area[]
  item: refs.ItemRef
  reason: Reason
  remove: Area[]
}

export type Date = string

export type OrderLine = {
  after: refs.ItemRef | null
  item: refs.ItemRef
  lane: string
  reason: Reason
}

export type Overlaps = {
  after: number
  before: number
}

export type PlanDraft = {
  areas: AreaLine[]
  kinds?: Record<string, AreaKind>
  order: OrderLine[]
  overlaps?: Overlaps
  relations: RelationLine[]
  triggers: PlannerTrigger[]
}

export type PlannerTrigger = {
  at: Date
  kind: string
  subject: refs.SubjectRef
}

export type Proposal = {
  patch: actions.ItemPatch
  relations?: actions.ItemRelation[]
  type: "itemPatch"
} | {
  action: actions.ChangeAction
  type: "changeAction"
} | {
  action: actions.RunAction
  type: "runAction"
} | {
  order: workOrder.WorkOrderDraft
  type: "workOrder"
} | {
  memory: memory.MemoryDraft
  type: "memory"
} | {
  plan: PlanDraft
  type: "plan"
}

export type Reason = string

export type RelationLine = {
  add: actions.ItemRelation[]
  item: refs.ItemRef
  reason: Reason
  remove: actions.ItemRelation[]
}

export type Suggestion = {
  body: string
  createdAt: Date
  decidedAt?: Date
  decidedBy?: string
  dedupeKey: string
  edit?: SuggestionEdit
  error?: string
  expiresAt: Date
  id: string
  jobRun?: string
  kind: string
  proposal?: Proposal
  state: SuggestionState
  subject: refs.SubjectRef
  subjectVersion: string
  title: string
}

export type SuggestionEdit = {
  drop: number[]
}

export type SuggestionState = "open" | "accepted" | "dismissed" | "expired" | "done" | "failed"

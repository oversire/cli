// Generated from contract/schema/work.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as actions from './actions'
import type * as plan from './plan'

export type CIDigest = {
  day: string
  facts: string[]
  summary?: string
}

export type CatchConfirm = {
  id: string
}

export type CatchCounts = {
  ciFails: number
  ciFixed: number
  commits: number
  merges: number
  questions: number
  releases: number
}

export type CatchLine = {
  at?: string
  ids: string[]
  mark: CatchMark
  reason?: string
  text: string
}

export type CatchMark = string

export type CatchNow = {
  action?: string
  key: string
  mark: CatchMark
  since: string
  text: string
}

export type CatchPending = {
  event?: string
  id?: string
  key?: string
  kind: string
  reason?: string
  text: string
  yours: boolean
}

export type CatchRecap = {
  at: string
  decided: CatchLine[]
  lines: CatchLine[]
}

export type CatchRow = {
  at?: string
  key: string
  mark: CatchMark
  note: string
  ships: string[]
  title: string
}

export type CatchStatus = {
  at: string
  byAI: boolean
  handled: string
  headline: string
  state: string
  steps: CatchStep[]
}

export type CatchStep = {
  kind: string
  text: string
}

export type CatchUp = {
  board: CatchRow[]
  counts: CatchCounts
  decided: CatchLine[]
  folded: boolean
  lastWords?: CatchWords
  lines: CatchLine[]
  now?: CatchNow
  pending: CatchPending[]
  recap?: CatchRecap
  since?: string
  status?: CatchStatus
}

export type CatchWords = {
  at: string
  key: string
  kind: string
  text: string
}

export type EpicForecast = {
  end?: string
  lateBy?: number
  start: string
}

export type EpicInfo = {
  done: number
  id: string
  shortId: string
  targetDate?: string
  title: string
  total: number
}

export type EpicMember = {
  key: string
  state?: string
  status?: string
  title: string
}

export type EpicProgress = {
  done: number
  open: number
  readyToClose: boolean
  started: number
  total: number
}

export type EpicRow = {
  done: number
  eventKey: string
  health?: string
  id: string
  lateDays?: number
  lead?: string
  mine?: boolean
  next: string[]
  progress: string
  project: string
  readyToClose?: boolean
  shortId: string
  started: number
  state: string
  targetDate?: string
  title: string
  total: number
  unsent?: Unsent
}

export type EpicStep = {
  critical?: boolean
  end?: string
  key: string
  number: number
  slack?: number
  start?: string
  state: string
  title: string
  waitsOnKey?: string
  waitsOnStep?: number
}

export type EpicView = {
  done: string[]
  eventKey: string
  forecast: EpicForecast
  goal?: string
  health?: string
  id: string
  lateDays?: number
  lead?: string
  links?: plan.PlanLink[]
  members: EpicMember[]
  mine?: boolean
  next?: string
  progress: EpicProgress
  project: string
  relations: RelationCounts
  shortId: string
  startDate?: string
  state: string
  steps: EpicStep[]
  targetDate?: string
  title: string
  unsent?: Unsent
  url: string
}

export type ItemAttachment = {
  at?: string
  id: string
  mimeType?: string
  name: string
  size: number
  url?: string
}

export type ItemComment = {
  agent?: string
  at: string
  author?: string
  body: string
  edited?: boolean
  id: string
  unsent?: boolean
  url: string
}

export type ItemDeleted = {
  agent?: string
  at: string
  by?: string
  until: string
}

export type ItemDraft = {
  alternatives?: string[]
  body?: string
  fields?: Record<string, string>
  project?: string
  reason?: string
  title?: string
}

export type ItemList = {
  cut?: string
  items: ItemRow[]
  total: number
}

export type ItemRelated = {
  done: boolean
  key: string
  kind: actions.RelationKind
  title: string
}

export type ItemRow = {
  assignees: string[]
  blockedBy?: string[]
  blocks?: string[]
  createdAt?: string
  doneAt?: string
  dueDate?: string
  epic?: string
  estimate?: string
  favorite?: boolean
  group: string
  key: string
  labels: string[]
  parent?: string
  priority?: string
  project: string
  startDate?: string
  status?: string
  statusId?: string
  subDone?: number
  subTotal?: number
  title: string
  unread?: boolean
  unsent?: Unsent
  updatedAt: string
  url: string
}

export type ItemView = {
  areas?: string[]
  assignees: string[]
  attachments?: ItemAttachment[]
  blockedBy?: string[]
  blocks?: string[]
  body?: string
  can?: string[]
  commentCount: number
  comments?: ItemComment[]
  commentsNote?: string
  createdAt?: string
  cut?: string
  deleted?: ItemDeleted
  doneAt?: string
  dueDate?: string
  epic?: string
  epicInfo?: EpicInfo
  estimate?: string
  favorite?: boolean
  group: string
  images?: Record<string, string>
  key: string
  labels: string[]
  lastComment?: LastComment
  links?: string[]
  notes?: string[]
  parent?: string
  parentInfo?: ParentInfo
  priority?: string
  project: string
  relations?: ItemRelated[]
  revision?: number
  siblings?: SubItemRow[]
  startDate?: string
  status?: string
  statusId?: string
  subDone?: number
  subItems: SubItemRow[]
  subTotal?: number
  title: string
  unread?: boolean
  unsent?: Unsent
  updatedAt: string
  url: string
}

export type LastComment = {
  author?: string
  body?: string
  createdAt: string
  id: string
  url: string
}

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

export type ParentInfo = {
  closed: boolean
  done: number
  key: string
  status?: string
  title: string
  total: number
}

export type ProjectList = {
  projects: ProjectRow[]
}

export type ProjectRow = {
  account: string
  blocked: number
  identifier: string
  inProgress: number
  name: string
  open: number
  url: string
  vendor: string
}

export type RefusedChange = {
  at: string
  id: string
  now?: string
  reason: string
  text: string
}

export type RelationCounts = {
  failed: number
  loaded: number
  total: number
}

export type SubItemRow = {
  done: boolean
  key: string
  status?: string
  statusId?: string
  title: string
  unsent?: string
}

export type Unsent = {
  comments?: number
  count: number
  fields?: string[]
  nextTry?: string
  reason?: string
  refused?: RefusedChange[]
  since?: string
  tracker: string
}

// Generated from contract/schema/review.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as runbook from './runbook'

export type Anchor = CodeAnchor | PlanAnchor

export type BackfillRequest = {
  dryRun: boolean
  key?: Key
}

export type BackfillResult = {
  checked: number
  rows: BackfillRow[]
  skipped: number
}

export type BackfillRow = {
  commits?: number
  from?: string
  key: Key
  reason?: string
  repo?: string
  source: LandedSource
  to?: string
}

export type CodeAnchor = {
  from?: number
  line: number
  path: string
  repo: string
  side?: "old" | "new"
}

export type CommentDraft = {
  anchor: Anchor
  kind?: Kind
  text: string
}

export type CommentEdit = {
  text: string
}

export type CommentReply = {
  text: string
}

export type CommentState = "pending" | "submitted" | "answered"

export type Date = string

export type Delivery = "sent" | "queued" | "newSession" | "none"

export type DiffHunk = {
  header: string
  lines: DiffLine[]
  newLines: number
  newStart: number
  oldLines: number
  oldStart: number
}

export type DiffLine = {
  kind: "ctx" | "add" | "del"
  new?: number
  old?: number
  text: string
}

export type FileDiff = {
  binary: boolean
  full?: boolean
  hunks: DiffHunk[]
  oldPath?: string
  path: string
  repo: string
  status: FileStatus
  truncated: boolean
}

export type FileStatus = "A" | "M" | "D" | "R"

export type Key = string

export type Kind = "code" | "plan"

export type LandedRepo = {
  added?: number
  base: string
  branch?: string
  commits: number
  files?: number
  from?: string
  mode?: "fastForward" | "rebase"
  name: string
  path: string
  pushed: boolean
  reason?: string
  ref?: string
  removed?: number
  source: LandedSource
  to: string
  web?: string
}

export type LandedSource = "merge" | "reflog" | "count" | "none"

export type MergeCaller = {
  harness?: string
  harnessSession?: string
  paneKey?: string
  session?: string
}

export type MergeMode = "fastForward" | "rebase" | "conflict"

export type MergeRequest = {
  caller?: MergeCaller
  items?: Key[]
  removeGroup: boolean
  setDone?: boolean
}

export type MergeResult = {
  error?: string
  merged: boolean
  notPushed: NotPushed[]
  removed: boolean
  repos: RepoMerge[]
  trackerError?: string
}

export type NotPushed = {
  ahead: number
  base: string
  items?: Key[]
  machine?: string
  repo: string
  root: string
}

export type PRUpdate = {
  caller?: MergeCaller
  cleanup: boolean
  prs: ReviewPR[]
}

export type PRUpdateResult = {
  kept?: string
  key: Key
  merged: boolean
  removed: boolean
}

export type PlanAnchor = {
  block: string
}

export type PlanBlock = {
  heading: string
  id: string
  markdown: string
}

export type PlanDoc = {
  blocks: PlanBlock[]
  key: Key
  root?: string
  subitems?: PlanSubitem[]
  title?: string
  version: number
}

export type PlanSubitem = {
  key?: string
  title: string
}

export type RepoMerge = {
  conflictFiles?: string[]
  head?: string
  item?: Key
  name: string
  result: "merged" | "rebased" | "conflict" | "skipped"
}

export type ReviewApproval = {
  at: Date
  heads: ReviewHead[]
  round: number
  stale: boolean
  staleBy?: "heads" | "worked"
}

export type ReviewChangesLink = {
  part?: Key
  title: string
  url: string
}

export type ReviewComment = {
  anchor: Anchor
  answeredAt?: Date
  createdAt: Date
  excerpt?: string
  id: string
  key: Key
  reply?: string
  round: number
  state: CommentState
  text: string
  updatedAt?: Date
}

export type ReviewCommit = {
  items?: string[]
  sha: string
  subject: string
}

export type ReviewDetail = {
  comments: ReviewComment[]
  files: ReviewFile[]
  plan?: PlanDoc
  rounds: ReviewRound[]
  summary: ReviewSummary
}

export type ReviewEvent = {
  event: "review.ready" | "review.changed" | "review.merged" | "review.conflict"
  key: Key
  kind: Kind
  machine?: string
  type: "review"
}

export type ReviewFile = {
  added: number
  binary: boolean
  item?: Key
  oldPath?: string
  path: string
  removed: number
  repo: string
  status: FileStatus
  untracked?: boolean
  viewed: boolean
  viewedStale?: boolean
}

export type ReviewFileLink = {
  item?: Key
  path: string
  repo: string
  url: string
}

export type ReviewHead = {
  dirty: boolean
  repo: string
  sha: string
}

export type ReviewLandedLink = {
  item?: Key
  repo: string
  url: string
}

export type ReviewLinks = {
  changes: ReviewChangesLink[]
  files: ReviewFileLink[]
  landed: ReviewLandedLink[]
  refusal?: string
}

export type ReviewMachine = {
  error?: string
  machine: string
}

export type ReviewMode = "local" | "pr"

export type ReviewPR = {
  base: string
  branch: string
  folder?: string
  headSha: string
  number: number
  repo: string
  state: "open" | "merged" | "closed"
  url: string
}

export type ReviewPart = {
  approval?: ReviewApproval
  group?: string
  key: Key
  mergedAt?: Date
  note?: string
  pending: number
  readyAt?: Date
  root: string
  round: number
  session?: ReviewSession
  state: ReviewState
  unanswered: number
}

export type ReviewReady = {
  kind?: Kind
  mode?: ReviewMode
  note?: string
  prs?: ReviewPR[]
  root?: string
}

export type ReviewRepo = {
  added: number
  ahead: number
  base: string
  behind: number
  branch: string
  commits?: ReviewCommit[]
  conflictFiles?: string[]
  dirty: boolean
  files: number
  item?: Key
  merge: MergeMode
  name: string
  path?: string
  removed: number
}

export type ReviewRound = {
  answeredAt?: Date
  count: number
  deliveredAt?: Date
  delivery: Delivery
  error?: string
  item?: Key
  n: number
  session?: string
  submittedAt: Date
  summary?: string
  trackerError?: string
  verdict: Verdict
}

export type ReviewSession = {
  canSend: boolean
  harness?: string
  id?: string
  profile?: string
  state: SessionState
}

export type ReviewState = "ready" | "waiting" | "conflict" | "merged"

export type ReviewSummary = {
  approval?: ReviewApproval
  group?: string
  key: Key
  kind: Kind
  landed?: LandedRepo[]
  machine: string
  mergedAt?: Date
  mode?: ReviewMode
  note?: string
  parts?: ReviewPart[]
  pending: number
  prs?: ReviewPR[]
  readyAt?: Date
  repos: ReviewRepo[]
  root: string
  round: number
  session?: ReviewSession
  state: ReviewState
  subitems: string[]
  title?: string
  unanswered: number
  updatedAt: Date
}

export type ReviewsPage = {
  machines?: ReviewMachine[]
  notPushed: NotPushed[]
  reviews: ReviewSummary[]
}

export type SessionState = "idle" | "working" | "ended" | "none"

export type SubmitReview = {
  kind?: Kind
  launch?: runbook.AgentLaunch
  postToTracker: boolean
  summary?: string
  verdict: Verdict
  writeTracker?: boolean
}

export type Verdict = "requestChanges" | "approve"

export type ViewedMark = {
  path: string
  repo: string
  viewed: boolean
}

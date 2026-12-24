// Generated from contract/schema/artifact.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as review from './review'

export type ArtifactAnswer = {
  artifact: ArtifactRow
  next: ArtifactNext
  sessionLink?: ArtifactLinkNote
  unchanged?: boolean
  version: number
  warnings?: string[]
}

export type ArtifactCopy = {
  at: string
  private?: boolean
  reason?: string
  state: ArtifactCopyState
  static?: boolean
  target: ArtifactTarget
  unchecked?: boolean
  url?: string
  version: number
}

export type ArtifactCopyState = "published" | "waiting" | "refused" | "failed"

export type ArtifactCreated = {
  artifact: ArtifactRow
  draft: string
  live: string
  sessionLink?: ArtifactLinkNote
}

export type ArtifactDelivery = {
  at?: string
  error?: string
  label: string
  path?: string
  session?: string
  state: string
}

export type ArtifactDetail = {
  artifact: ArtifactRow
  copies: ArtifactCopy[]
  exportFormats?: ArtifactExportFormat[]
  versions: ArtifactVersion[]
}

export type ArtifactDraft = {
  at: string
  bytes: number
  files: number
}

export type ArtifactExport = {
  board?: string
  draft?: boolean
  format: ArtifactExportFormat
  paper?: "letter" | "a4"
  version?: number
}

export type ArtifactExportFormat = "pdf" | "png" | "html" | "md" | "docx"

export type ArtifactFeedback = {
  artifact: ArtifactId
  batch: string
  comments?: string[]
  count: number
  delivery: ArtifactDelivery
  message: string
  name: string
  version: number
}

export type ArtifactFeedbackPage = {
  batches: ArtifactFeedback[]
}

export type ArtifactFeedbackWait = {
  harness?: string
  max?: string
  session?: string
}

export type ArtifactFile = {
  as: string
  path: string
}

export type ArtifactFrame = {
  draft?: boolean
  id: ArtifactId
  tickets: Key[]
  type: "artifact"
}

export type ArtifactId = string

export type ArtifactInstall = {
  system: ArtifactId
}

export type ArtifactKind = "html" | "doc" | "canvas" | "report" | "react" | "design-system"

export type ArtifactLink = {
  account?: string
  bundle?: boolean
  claude: string
  harness?: string
  session?: string
  version: number
}

export type ArtifactLinkNote = {
  link: ArtifactSessionLink
  result: "linked" | "same" | "other" | "none"
}

export type ArtifactMove = {
  id?: ArtifactId
  project?: string
  to: ArtifactTarget
}

export type ArtifactMoveResult = {
  kept: ArtifactAnswer[]
  moved: ArtifactAnswer[]
}

export type ArtifactNew = {
  agent?: string
  caller?: review.MergeCaller
  harness?: string
  kind?: "page" | "canvas" | "doc" | "design-system"
  name?: string
  noSystem?: boolean
  project?: string
  session?: string
  tickets?: Key[]
  title?: string
}

export type ArtifactNext = {
  account?: string
  base_version?: string
  files?: ArtifactFile[]
  id?: ArtifactId
  link?: string
  next: "done" | "refused" | "publish_with_mcp" | "wrong_account" | "waiting" | "read_with_mcp"
  project?: string
  reason?: string
  save_to?: string
  session?: string
  slug?: string
  steps?: ArtifactReadStep[]
  stored?: string
  then?: string
  tool?: string
  unchecked?: boolean
}

export type ArtifactPending = {
  items: ArtifactNext[]
}

export type ArtifactPull = {
  caller?: review.MergeCaller
  dir?: string
  harness?: string
  id?: ArtifactId
  link: string
  name?: string
  session?: string
  tickets?: Key[]
}

export type ArtifactPut = {
  agent?: string
  caller?: review.MergeCaller
  dir?: string
  harness?: string
  id?: ArtifactId
  name?: string
  project?: string
  session?: string
  tickets?: Key[]
  title?: string
  to?: string
}

export type ArtifactReadStep = {
  for?: "each file" | "each upload"
  note?: string
  save_as?: string
  tool: string
}

export type ArtifactRow = {
  comments: number
  copy?: ArtifactCopy
  draft?: ArtifactDraft
  id: ArtifactId
  kind?: ArtifactKind
  latest: number
  live?: string
  local: string
  machine: string
  name: string
  path?: string
  project?: string
  session?: ArtifactSessionLink
  systems?: ArtifactId[]
  target: ArtifactTarget
  tickets: Key[]
  tier?: ArtifactTier
  title?: string
  updatedAt: string
  uses?: string[]
}

export type ArtifactSession = {
  folder?: string
  harness?: string
  harnessSession?: string
  id: string
  lastTurn?: string
  machine?: string
  runtime?: string
  title?: string
}

export type ArtifactSessionLink = {
  by?: string
  cause?: "new" | "put" | "pull" | "here" | "set" | "clear" | "web" | "app" | "wait"
  linkedAt?: string
  reason?: string
  session?: ArtifactSession
  state: ArtifactSessionState
}

export type ArtifactSessionLinkEntry = {
  by?: string
  cause?: "new" | "put" | "pull" | "here" | "set" | "clear" | "web" | "app" | "wait"
  linkedAt: string
  session: ArtifactSession
  until?: string
  version: number
}

export type ArtifactSessionPage = {
  artifact: ArtifactId
  history: ArtifactSessionLinkEntry[]
  link: ArtifactSessionLink
  sessions: ArtifactSession[]
}

export type ArtifactSessionSet = {
  clear?: boolean
  here?: review.MergeCaller
  session?: string
}

export type ArtifactSessionState = string

export type ArtifactSettings = {
  designSystem?: ArtifactId
}

export type ArtifactShare = {
  artifact: ArtifactId
  by: string
  createdAt: string
  id: string
  label?: string
  revokedAt?: string
  scope: ArtifactShareScope
  url: string
  version?: number
}

export type ArtifactShareNew = {
  label?: string
  reuse?: boolean
  scope?: ArtifactShareScope
  version?: number
}

export type ArtifactShareScope = string

export type ArtifactShareScopeInfo = {
  available: boolean
  detail?: string
  label: string
  reason?: string
  scope: ArtifactShareScope
}

export type ArtifactSharesPage = {
  scopes: ArtifactShareScopeInfo[]
  shares: ArtifactShare[]
}

export type ArtifactTarget = string

export type ArtifactTargets = {
  projects: Record<string, ArtifactTarget>
}

export type ArtifactTickets = {
  add?: Key[]
  remove?: Key[]
}

export type ArtifactTier = "A" | "B" | "C"

export type ArtifactVersion = {
  at: string
  by: string
  bytes: number
  files: number
  label?: string
  local?: string
  n: number
  tier: ArtifactTier
}

export type ArtifactsMachine = {
  error?: string
  machine: string
}

export type ArtifactsPage = {
  artifacts: ArtifactRow[]
  machines?: ArtifactsMachine[]
}

export type Key = string

export type SessionAccount = {
  account: string
  at: string
  session: string
  source: "cli" | "defined"
}

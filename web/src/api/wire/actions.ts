// Generated from contract/schema/actions.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as refs from './refs'
import type * as store from './store'

export type ActionKind = "read" | "change" | "outward" | "settings"

export type AgentSecretRef = {
  agent: string
  scope: string
}

export type ChangeAction = {
  body?: string
  type: "approve"
} | {
  body: string
  type: "request-changes"
} | {
  body: string
  type: "comment"
} | {
  headSha?: string
  method: MergeMethod
  type: "merge"
} | {
  type: "close"
}

export type ItemPatch = {
  assignees?: string[]
  bodyMarkdown?: string
  dueDate?: string
  estimate?: string
  labels?: string[]
  parent?: string
  priority?: string
  revision?: number
  startDate?: string
  status?: string
  title?: string
}

export type ItemRelation = {
  item: refs.ItemRef
  kind: RelationKind
}

export type LaunchEnv = Record<string, string>

export type LaunchEnvSecrets = Record<string, AgentSecretRef>

export type LaunchRequest = {
  agent: string
  baseBranch?: string
  branch?: string
  command?: string
  definedAccount?: store.AgentAccountDefID
  effort?: string
  env?: LaunchEnv
  envSecrets?: LaunchEnvSecrets
  environment?: string
  inPlace?: boolean
  item?: refs.ItemRef
  key?: string
  mode?: store.AgentMode
  model?: string
  name?: string
  note?: string
  overseer?: string
  profile?: string
  prompt: string
  repo: string
  runtimeAgent?: string
  tab?: LaunchTab
  title?: string
  workDir?: string
}

export type LaunchTab = {
  key: string
  title: string
}

export type MergeMethod = "merge" | "rebase" | "squash"

export type RelationKind = "blockedBy" | "blocks" | "relatesTo" | "duplicate"

export type RelationPatch = {
  add: ItemRelation[]
  remove: ItemRelation[]
}

export type RunAction = "rerun" | "rerunFailed" | "cancel"

// Generated from contract/schema/refs.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type AccountID = {
  id: string
  provider: ProviderID
}

export type ChangeRef = {
  number: number
  repo: RepoRef
  url: string
}

export type ItemRef = {
  id: string
  key: string
  project: ProjectRef
  url: string
}

export type JobRef = {
  id: string
  run: RunRef
}

export type PersonDetail = {
  email?: string
  id: string
  login?: string
  machines?: string[]
  name: string
  sources?: string[]
}

export type PersonRef = {
  id: string
  login?: string
  name: string
}

export type ProjectRef = {
  account: AccountID
  id: string
  key?: string
}

export type ProviderID = string

export type RepoRef = {
  account: AccountID
  path: string
  url: string
}

export type RunRef = {
  account: AccountID
  attempt: number
  id: string
  repo?: RepoRef
}

export type SessionRef = {
  id: string
  workspace: WorkspaceRef
}

export type SubjectRef = {
  kind: "project"
  ref: ProjectRef
} | {
  kind: "item"
  ref: ItemRef
} | {
  kind: "repo"
  ref: RepoRef
} | {
  kind: "change"
  ref: ChangeRef
} | {
  kind: "run"
  ref: RunRef
} | {
  kind: "job"
  ref: JobRef
} | {
  kind: "workspace"
  ref: WorkspaceRef
} | {
  kind: "session"
  ref: SessionRef
}

export type WorkspaceRef = {
  account: AccountID
  id: string
}

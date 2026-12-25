// Generated from contract/schema/mirror.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type Date = string

export type MirrorDoc = {
  at: Date
  body?: Record<string, unknown>
  deleted?: boolean
  hash: string
  id: string
  kind: MirrorKind
  seq: number
  v: number
}

export type MirrorFrame = {
  epoch: string
  head: number
  type: "mirror"
}

export type MirrorHead = {
  appVersion?: string
  epoch: string
  floor: number
  head: number
  publishedAt?: Date
  readers?: MirrorReader[]
  ready: boolean
  source?: string
  sourceMachine?: string
  sourceName?: string
  sourceOnline?: boolean
}

export type MirrorIndex = {
  docs: {
    hash: string
    id: string
    kind: MirrorKind
  }[]
  epoch: string
  head: number
}

export type MirrorKind = "project" | "item" | "runs" | "prs" | "activity" | "settings" | "catalog" | "ciJobs" | "ciChecks" | "ciState" | "ciHistory"

export type MirrorPage = {
  docs: MirrorDoc[]
  epoch: string
  more: boolean
  next: number
  reset: boolean
}

export type MirrorPut = {
  appVersion: string
  docs: MirrorDoc[]
  epoch: string
  ready?: boolean
  source: string
  sourceName: string
}

export type MirrorPutResult = {
  applied: number
  head: MirrorHead
  same: number
}

export type MirrorReader = {
  device?: string
  head: number
  machine: string
  name: string
  seenAt: Date
}

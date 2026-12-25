// Generated from contract/schema/stream.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as link from './link'
import type * as notice from './notice'

export type FeedClient = {
  ids?: string[]
  notice?: notice.Notice
  open?: link.OpenRoute
  t: "client"
  type: "notice" | "noticeRemoved" | "openRoute"
}

export type FeedEvent = {
  item?: string
  kind: string
  machine?: string
  parent?: string
  project?: string
  repo?: string
  seq: number
  session?: string
  t: "event"
  trace?: string
}

export type FeedGap = {
  head: number
  t: "gap"
}

export type FeedHead = {
  boot: string
  epoch: string
  head: number
  state: FeedRevisions
}

export type FeedHello = {
  boot: string
  epoch: string
  head: number
  state: FeedRevisions
  t: "hello"
  version: string
}

export type FeedLive = {
  seq: number
  t: "live"
}

export type FeedPong = {
  seq: number
  t: "pong"
}

export type FeedRevisions = Record<string, number>

export type FeedState = {
  state: FeedRevisions
  t: "state"
}

export type FeedSub = {
  after?: number
  epoch?: string
  state?: boolean
  sub: string[]
}

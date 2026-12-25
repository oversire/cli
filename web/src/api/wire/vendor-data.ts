// Generated from contract/schema/vendor-data.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as event from './event'
import type * as refs from './refs'

export type Date = string

export type VendorAccountState = {
  account: refs.AccountID
  blockedUntil?: Date
  error?: string
  live?: "off" | "connecting" | "live" | "retrying" | "stopped"
  polledAt?: Date
  ready: boolean
}

export type VendorDataState = {
  accounts: VendorAccountState[]
  missing: string[]
  polling: boolean
  reader: "daemon" | "app" | "none"
  ready: boolean
}

export type VendorMark = {
  actor?: string
  actorType: event.ActorType
  attempt?: number
  id: string
  kind: "item" | "epic" | "run"
  status?: string
  via?: string
}

export type VendorRefresh = {
  hint?: boolean
  marks?: VendorMark[]
  projects?: refs.ProjectRef[]
  repos?: string[]
  wait?: number
}

export type VendorRefreshAnswer = {
  done: boolean
  failed: {
    error: string
    place: string
  }[]
}

// Generated from contract/schema/web.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as daemon from './daemon'
import type * as stream from './stream'

export type WebAccess = "answer" | "full"

export type WebCode = {
  code: string
  expiresAt: daemon.Date
  url: string
}

export type WebDevice = {
  access?: WebAccess
  active: boolean
  deviceId: string
  lastSeen?: daemon.Date
  name: string
  pairedAt: daemon.Date
}

export type WebDeviceAccess = {
  access: WebAccess
}

export type WebDevicesPage = {
  devices: WebDevice[]
}

export type WebHttps = {
  error?: string
  on: boolean
  url?: string
}

export type WebHttpsSet = {
  on: boolean
}

export type WebPair = {
  access: WebAccess
  code: string
}

export type WebReport = {
  at: daemon.Date
  before?: string[]
  call?: string
  count: number
  kind: "render" | "error" | "promise" | "call" | "network" | "preload"
  message: string
  part?: string
  route?: string
  stack?: string
  status?: number
  trace?: string
}

export type WebReports = {
  build?: string
  dropped?: number
  refused?: number
  reports: WebReport[]
  tab: string
}

export type WebSession = {
  access: WebAccess
  deviceId?: string
  home: daemon.MachineName
  homeUrl?: string
  https?: string
  local: boolean
  machine: daemon.MachineName
  name?: string
  stream?: stream.FeedHead
}

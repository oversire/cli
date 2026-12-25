// Generated from contract/schema/popover.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as link from './link'
import type * as notice from './notice'

export type Popover = {
  at: string
  tabs: PopoverTab[]
}

export type PopoverBar = {
  label: string
  level: "ok" | "warn" | "high" | "reached"
  mark?: number
  percent: number
  text: string
}

export type PopoverLink = {
  label: string
  route: link.RoutePath
}

export type PopoverRow = {
  bars?: PopoverBar[]
  buttons?: notice.NoticeButton[]
  chip?: string
  detail?: string
  expected?: number
  id: string
  note?: string
  route: link.RoutePath
  since?: string
  title: string
  tone: PopoverTone
}

export type PopoverSection = {
  count: number
  empty: string
  more?: PopoverLink
  rows: PopoverRow[]
  title: string
}

export type PopoverTab = {
  id: "now" | "runs" | "work" | "limits"
  sections: PopoverSection[]
  title: string
}

export type PopoverTone = "run" | "ok" | "fail" | "warn" | "wait" | "idle"

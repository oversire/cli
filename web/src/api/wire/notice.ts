// Generated from contract/schema/notice.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as link from './link'

export type ClientState = {
  idle: number
  links: boolean
  notices: boolean
  type: "client"
}

export type Handoff = {
  text: string
}

export type HandoffRef = {
  id: string
}

export type ItemNotices = {
  added?: NotifyScope
  agentDone?: boolean
  agentWaiting?: boolean
  assigned?: boolean
  closed?: NotifyScope
  comment?: NotifyScope
  intake?: boolean
  mention?: boolean
  otherFields?: NotifyScope
  status?: NotifyScope
}

export type Notice = {
  at: string
  body: string
  buttons: NoticeButton[]
  id: string
  level: NoticeLevel
  route: link.RoutePath
  sound: boolean
  subtitle: string
  thread: string
  title: string
}

export type NoticeButton = {
  call?: NoticeCall
  destructive?: boolean
  id: string
  input?: NoticeInput
  label: string
  route?: link.RoutePath
}

export type NoticeCall = {
  body: NoticePress
  method: "POST"
  path: string
}

export type NoticeFrame = {
  notice: Notice
  type: "notice"
}

export type NoticeInput = {
  field: "text"
  placeholder: string
}

export type NoticeLevel = "passive" | "active" | "timeSensitive"

export type NoticePress = {
  button: string
  text?: string
}

export type NoticeRemovedFrame = {
  ids: string[]
  type: "noticeRemoved"
}

export type NoticeSettings = {
  ci?: {
    cancelled?: boolean
    failed?: boolean
    other?: boolean
    problems?: boolean
    started?: boolean
    succeeded?: boolean
  }
  items?: ItemNotices
  mutedMachines?: string[]
  quiet?: {
    from?: string
    to?: string
  }
  sessionDone?: boolean
  sound?: {
    asks?: boolean
    fails?: boolean
    ready?: boolean
  }
  unreadDot?: boolean
}

export type NoticesPage = {
  notices: Notice[]
}

export type NotifyScope = {
  any?: boolean
  mine?: boolean
}

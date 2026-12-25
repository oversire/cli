// Generated from contract/schema/event.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type ActorType = "human" | "agent" | "system" | "provider"

export type Date = string

export type Event = {
  actor: string
  actorType: ActorType
  at: Date
  cause?: string
  corr?: string
  id: string
  item?: Key
  kind: Kind
  machine?: string
  onBehalf?: string
  parentItem?: Key
  payload?: Record<string, unknown>
  private?: true
  project?: string
  provider?: string
  repo?: string
  seenAt: Date
  seq: number
  session?: string
  summary: string
  trace?: string
  via: string
}

export type EventAppend = {
  events: EventDraft[]
}

export type EventAppendResult = {
  accepted: number
  head: number
}

export type EventDraft = {
  actor: string
  actorType: ActorType
  at: Date
  cause?: string
  corr?: string
  id: string
  item?: Key
  kind: Kind
  machine?: string
  onBehalf?: string
  parentItem?: Key
  payload?: Record<string, unknown>
  private?: true
  project?: string
  provider?: string
  repo?: string
  session?: string
  summary: string
  trace?: string
  via: string
}

export type EventFrame = {
  event: Event
  type: "event"
}

export type EventPage = {
  events: Event[]
  head: number
  more: boolean
  next: number
}

export type EventQuery = {
  after?: number
  item?: Key
  kinds?: string[]
  limit?: number
  tree?: boolean
}

export type ItemLink = {
  item: Key
  parent?: Key
}

export type ItemLinks = {
  links: ItemLink[]
}

export type Key = string

export type Kind = string

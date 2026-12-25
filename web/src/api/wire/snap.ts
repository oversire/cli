// Generated from contract/schema/snap.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type SnapAdded = {
  basket: string
  shot: string
}

export type SnapBasket = {
  createdAt: string
  id: string
  key?: string
  missing?: string[]
  project: string
  revision: number
  sentAt?: string
  session?: string
  shots: SnapShot[]
  state: SnapState
  text?: string
  title?: string
  to?: SnapTarget
  url?: string
  why?: SnapReason
}

export type SnapKind = "window" | "area" | "paste"

export type SnapList = {
  baskets: SnapBasket[]
}

export type SnapMark = {
  note?: string
  rect: SnapRect
}

export type SnapReason = "window" | "last" | "picked"

export type SnapRect = {
  h: number
  w: number
  x: number
  y: number
}

export type SnapSend = {
  key?: string
  session?: string
  to?: SnapTarget
}

export type SnapSendResult = {
  basket: SnapBasket
  summary: string
}

export type SnapSet = {
  project: string
  revision: number
  shots: SnapShotEdit[]
}

export type SnapShot = {
  addedAt: string
  app?: string
  crop?: SnapRect
  guess?: string
  height: number
  id: string
  kind: SnapKind
  marks: SnapMark[]
  note?: string
  title?: string
  width: number
}

export type SnapShotEdit = {
  crop?: SnapRect
  id: string
  marks: SnapMark[]
  note?: string
}

export type SnapState = "open" | "partial" | "sent"

export type SnapTarget = "intake" | "agent" | "item" | "session"

// Generated from contract/schema/session-stream.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type LeaseHolder = "you" | "other" | "desktop" | "none"

export type SessionTurn = {
  at: string
  origin?: "user" | "overseer" | "system"
  role: TurnRole
  seq: number
  text: string
  tool?: TurnTool
}

export type SessionTurnsPage = {
  more: boolean
  turns: SessionTurn[]
}

export type StreamClientFrame = {
  after?: number
  cols?: number
  rows?: number
  type: "attach"
  view: StreamView
} | {
  seq: number
  type: "ack"
} | {
  cols: number
  rows: number
  type: "control"
} | {
  type: "release"
} | {
  text: string
  type: "send"
} | {
  type: "interrupt"
}

export type StreamDaemonFrame = {
  cols: number
  reason?: string
  resizable: boolean
  rows: number
  source: StreamSource
  title?: string
  type: "attached"
  writable: boolean
} | {
  cols: number
  rows: number
  type: "resized"
} | {
  holder: LeaseHolder
  type: "lease"
} | {
  from: number
  to: number
  turns: SessionTurn[]
  type: "turns"
} | {
  reason: string
  type: "ended"
} | {
  code: string
  message: string
  type: "error"
}

export type StreamSource = "stream" | "poll" | "wire"

export type StreamView = "terminal" | "chat"

export type TurnRole = "user" | "assistant" | "tool" | "system"

export type TurnTool = {
  input?: string
  name: string
  status: "running" | "done" | "failed"
  summary?: string
}

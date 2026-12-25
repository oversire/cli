// Generated from contract/schema/logs.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type LogLine = {
  at: string
  attrs?: Record<string, string>
  level: "debug" | "info" | "warn" | "error"
  message: string
}

export type LogsPage = {
  fixed?: boolean
  level: "debug" | "info" | "warn" | "error"
  lines: LogLine[]
  more?: boolean
}

export type LogsSettings = {
  level: "debug" | "info"
}

export type TracePage = {
  more?: boolean
  others?: string[]
  rows: TraceRow[]
  trace: string
}

export type TraceRow = {
  at: string
  cause?: string
  item?: string
  signal: "event" | "log" | "web"
  source: string
  text: string
}

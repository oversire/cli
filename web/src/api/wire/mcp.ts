// Generated from contract/schema/mcp.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as daemon from './daemon'

export type McpKey = {
  lastUsed?: daemon.Date
  madeAt: daemon.Date
  name: string
}

export type McpKeyMade = {
  key: string
  madeAt: daemon.Date
  name: string
}

export type McpKeyNew = {
  name: string
}

export type McpServer = {
  keys: McpKey[]
  localUrl: string
  tools: number
  url?: string
}

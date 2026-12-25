// Generated from contract/schema/session-digest.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type EarlierTurn = {
  closing: string
  interrupted?: boolean
  prompt: string
}

export type HistoryBudget = {
  earlier?: number
  full?: number
  maxChars?: number
}

export type LastTurn = {
  interrupted?: boolean
  prompt: string
  text: string
  tools: number
}

export type SessionDigest = {
  earlier: EarlierTurn[]
  harness: string
  last: LastTurn[]
  sessionId: string
  source: "file" | "orca-terminal" | "runner"
  truncated: boolean
  turns: number
}

// Generated from contract/schema/ai-endpoint.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type AIEndpoint = {
  baseURL: string
  format: "openai" | "anthropic"
  id: string
  keySecret: string
  structured: boolean
  tools: boolean
}

export type AIPrice = {
  cachedPerMTok: number
  inputPerMTok: number
  outputPerMTok: number
}

export type AIRoute = {
  effort?: string
  endpoint: string
  maxInputTokens: number
  maxOutputTokens: number
  maxTurns: number
  model: string
  price: AIPrice
  taskKind: string
}

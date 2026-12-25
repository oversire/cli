// Generated from contract/schema/ai-task.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as refs from './refs'

export type AIInput = {
  context?: Record<string, string>
  text: string
}

export type AIKeySet = {
  baseURL?: string
  format?: "openai" | "anthropic"
  key: string
}

export type AIResult = {
  at: string
  engine: string
  schema: 1
  task: string
  text: string
  usage?: AIUsage
}

export type AIUsage = {
  cached?: number
  costUSD?: number
  input: number
  output: number
}

export type AITask = {
  deadline?: string
  id: string
  input: AIInput
  kind: string
  schema: 1
  subject?: refs.SubjectRef
}

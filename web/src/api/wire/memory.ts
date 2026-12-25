// Generated from contract/schema/memory.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as refs from './refs'

export type MemoryDraft = {
  kind?: MemoryKind
  scope: MemoryScope
  scopeRef?: refs.SubjectRef
  text: string
}

export type MemoryEntry = {
  id: string
  kind?: MemoryKind
  scope: MemoryScope
  scopeRef?: refs.SubjectRef
  source: "user" | "suggestion"
  suggestion?: string
  text: string
  updatedAt: string
}

export type MemoryKind = "fact" | "vision"

export type MemoryScope = "user" | "project" | "subject"

export type ProjectMemory = {
  facts: MemoryEntry[]
  project: string
}

// Generated from contract/schema/provider-event.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as refs from './refs'

export type EventSummary = {
  actor?: string
  conclusion?: string
  status?: string
  title?: string
}

export type ProviderEvent = {
  account: refs.AccountID
  action: string
  at: string
  id: string
  kind: string
  provider: refs.ProviderID
  schema: 1
  subject: refs.SubjectRef
  summary?: EventSummary
}

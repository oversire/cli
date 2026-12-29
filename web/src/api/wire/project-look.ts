// Generated from contract/schema/project-look.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as refs from './refs'

export type ProjectLook = {
  color?: string
  emoji?: string
  favorite?: boolean
  hidden?: boolean
  mark: "image" | "emoji" | "letter"
  muted?: boolean
  rev?: string
}

export type ProjectLooks = Record<string, ProjectLook>

export type ProjectTrackerSettings = {
  defaultAssignee?: refs.PersonRef
  description?: string
  editable: string[]
  features: Record<string, boolean>
  key?: string
  labels: TrackerStatus[]
  lead?: refs.PersonRef
  logo?: TrackerLogo
  members: TrackerMember[]
  name: string
  priorities: string[]
  project: string
  readOnlyFeatures: string[]
  statuses: TrackerStatus[]
  visibility?: "public" | "private"
}

export type TrackerLogo = {
  color?: string
  kind: "emoji" | "icon" | "image"
  value: string
}

export type TrackerMember = {
  person: refs.PersonRef
  role?: string
}

export type TrackerStatus = {
  color: string
  group?: string
  id: string
  name: string
}

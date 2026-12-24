// Generated from contract/schema/verify-stats.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type Date = string

export type VerifyBypass = {
  agents: VerifyBypassRow[]
  escapes: number
  hookBypasses?: number
  local: number
  refused: number
  repos: VerifyBypassRow[]
  turns: number
  unseenTurns: number
  verified: number
}

export type VerifyBypassRow = {
  escapes: number
  hookBypasses?: number
  local: number
  name: string
  refused: number
  turns: number
  unseenTurns: number
  verified: number
}

export type VerifyCounts = {
  cached: number
  ciJobsCovered?: number
  ran: number
  requests: number
  savedSeconds: number
  shared: number
}

export type VerifyRepoStats = {
  cachedRate: number
  mapKind?: string
  mapState?: string
  medianSeconds: number
  repo: string
  requests: number
  selected?: number
  targets?: number
}

export type VerifySlots = {
  machine: string
  total: number
  used: number
}

export type VerifyStats = {
  byHour: number[]
  bypass?: VerifyBypass
  cached: number
  ciJobsCovered?: number
  days: 7 | 30
  org?: string
  previous: VerifyCounts
  ran: number
  repos: VerifyRepoStats[]
  requests: number
  savedSeconds: number
  shared: number
  since: Date
  slots: VerifySlots[]
  until: Date
  waits: VerifyWaits
}

export type VerifyWaits = {
  medianSeconds: number
  memoryPressure?: "normal" | "warn" | "critical"
  over5min: number
  p90Seconds: number
  peakAt?: Date
  peakQueue: number
}

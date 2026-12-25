// Generated from contract/schema/ci-stats.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type CIFailThenPass = {
  event?: string
  failedRun: string
  minutes: number
  passedRun: string
  repo: string
  sha: string
  workflow: string
}

export type CILongRun = {
  at?: Date
  conclusion: string
  event?: string
  minutes: number
  number: number
  repo: string
  run: string
  url: string
  workflow: string
}

export type CIRepoStats = {
  findings: number
  medianMinutes: number
  minutes: number
  org: string
  p90Minutes: number
  passRate: number
  previousMinutes: number
  repo: string
  runs: number
}

export type CIRerunTop = {
  repo: string
  reruns: number
}

export type CIRunnerWait = {
  medianSeconds: number
  p90Seconds: number
  topRepo?: string
  topRepoSeconds?: number
}

export type CIStats = {
  byTrigger: CITriggerStats[]
  current: CITotals
  daily: CIStatsDay[]
  days: 7 | 30
  failThenPass: CIFailThenPass[]
  longest: CILongRun[]
  org?: string
  previous: CITotals
  previousDays?: number
  releaseShare: number
  report?: string
  repos: CIRepoStats[]
  rerunTop?: CIRerunTop
  runnerWait: CIRunnerWait
  since: Date
  until: Date
  weekly: CIWeekStats[]
  workflows: CIWorkflowStats[]
}

export type CIStatsDay = {
  day: Day
  minutes: number
  previousMinutes: number
}

export type CITotals = {
  failedRate: number
  hung: number
  hungMinutes?: number
  medianMinutes: number
  minutes: number
  p90Minutes: number
  passRate: number
  reruns: number
  runs: number
}

export type CITriggerStats = {
  event: string
  minutes: number
  runs: number
}

export type CIWeekStats = {
  minutes: number
  runs: number
  weekStart: Day
}

export type CIWorkflowStats = {
  avgMinutes: number
  failed: number
  minutes: number
  path?: string
  repo: string
  runs: number
  trigger: string
  workflow: string
}

export type Date = string

export type Day = string

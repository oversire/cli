// Generated from contract/schema/alerts.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as daemon from './daemon'
import type * as event from './event'

export type AlertAgent = "main" | "helper"

export type AlertAttempt = {
  at: Date
  channel: string
  status: number
}

export type AlertChannel = {
  createdAt: Date
  id: string
  kind: string
  lastSentAt?: Date
  name: string
  pausedAt?: Date
  pausedStatus?: number
  state: "active" | "paused"
  target: string
}

export type AlertChannelAdd = {
  kind: string
  name: string
  url: string
}

export type AlertChannelTest = {
  kind: string
  url: string
}

export type AlertHistoryPage = {
  from: Date
  rows: AlertHistoryRow[]
}

export type AlertHistoryRow = {
  agent?: AlertAgent
  attempts?: AlertAttempt[]
  endCause?: WaitEnd
  endedAt?: Date
  item?: event.Key
  machine: daemon.MachineName
  project?: string
  reason?: SkipReason
  repo?: string
  request: AlertRequest
  sentAt?: Date
  session?: string
  startedAt: Date
  state: "waiting" | "held" | "sent" | "skipped"
  wait: string
  waitedSec?: number
}

export type AlertOutcome = {
  at: Date
  channel?: string
  channelKind?: string
  channelName?: string
  channels?: number
  delayMin?: number
  item?: event.Key
  kind: "sent" | "skipped" | "channelPaused"
  machine?: daemon.MachineName
  reason?: SkipReason
  repo?: string
  request?: AlertRequest
  seq: number
  session?: string
  status?: number
  wait?: string
  waitedSec?: number
}

export type AlertReporterState = {
  device: string
  lastReportAt: Date
  machine: daemon.MachineName
  machines: ReportedMachine[]
}

export type AlertRequest = "permission" | "question" | "plan" | "turnQuestion" | "verifyQueue"

export type AlertSettings = {
  delayMin: number
  enabled: boolean
  includeText: boolean
  onAt?: Date
  requests: AlertRequest[]
}

export type AlertSettingsPatch = {
  delayMin?: number
  enabled?: boolean
  includeText?: boolean
  requests?: AlertRequest[]
}

export type AlertTestResult = {
  message: string
  ok: boolean
  status?: number
}

export type AlertsLink = {
  code: string
  hub: string
  name: string
}

export type AlertsState = {
  access: "ok" | "plan"
  channels: AlertChannel[]
  kinds: NotifierKind[]
  plan: string
  reporter?: AlertReporterState
  settings: AlertSettings
}

export type DaemonAlerts = {
  device?: string
  error?: string
  lastReportAt?: Date
  state: "off" | "unpaired" | "reporting" | "silent" | "refused" | "notHome"
}

export type Date = string

export type EndedWait = {
  at: Date
  end: WaitEnd
  id: string
}

export type NotifierKind = {
  available: boolean
  help?: string
  kind: string
  title: string
}

export type ReportedMachine = {
  checkedAt: Date
  machine: daemon.MachineName
  reachable: boolean
}

export type ReportedWait = {
  agent?: AlertAgent
  id: string
  item?: event.Key
  link?: string
  machine: daemon.MachineName
  project?: string
  repo?: string
  request: AlertRequest
  session: string
  startedAt: Date
  text?: string
}

export type ReporterSettings = {
  enabled: boolean
  includeText: boolean
  requests: AlertRequest[]
}

export type SkipReason = "answered" | "newPrompt" | "agentContinued" | "sessionEnded" | "sessionGone" | "alertsOff" | "requestOff" | "notPaid" | "noChannel" | "beforeOn" | "failed"

export type WaitEnd = "answer" | "prompt" | "agent" | "sessionEnd" | "gone"

export type WaitReport = {
  ack?: number
  at: Date
  ended: EndedWait[]
  machine: daemon.MachineName
  machines: ReportedMachine[]
  waits: ReportedWait[]
}

export type WaitReportAnswer = {
  cursor: number
  everySec: number
  outcomes: AlertOutcome[]
  settings: ReporterSettings
}

// The pure rules of the pages General, Projects, Repositories, Vendors, Alerts and Logs.

import type { AlertHistoryRow, AlertRequest } from '../../../api/wire/alerts'
import type { VendorKind } from '../../../api/wire/app-call'
import type { LogLine } from '../../../api/wire/logs'
import { hasWords } from '../../../shell/keys'

// The value at a path with dots, for example "items.comment.any".
export function read(value: unknown, path: string): unknown {
  return path.split('.').reduce<unknown>((v, key) => (v as Record<string, unknown> | undefined)?.[key], value)
}

// The three events at the top of Alerts. Each one is on, or on with a sound.
const TOP = {
  asks: { on: ['items.agentWaiting'], sound: 'sound.asks' },
  fails: { on: ['ci.failed'], sound: 'sound.fails' },
  ready: { on: ['sessionDone', 'items.agentDone'], sound: 'sound.ready' },
}
export type Top = keyof typeof TOP
export type Pick = 'sound' | 'notice' | 'off'

export function pickOf(notices: unknown, which: Top): Pick {
  const { on, sound } = TOP[which]
  if (!on.every((path) => read(notices, path))) return 'off'
  return read(notices, sound) ? 'sound' : 'notice'
}

// The keys to write. "Off" keeps the sound for the next time.
export function pickValues(which: Top, pick: Pick): Record<string, boolean> {
  const { on, sound } = TOP[which]
  const values = Object.fromEntries(on.map((path) => [path, pick !== 'off']))
  return pick === 'off' ? values : { ...values, [sound]: pick === 'sound' }
}

export type Owner = { id: string; repos?: { repo: string; tracked: boolean }[]; error?: string }
export type Hook = { target: string; vendor: string; state: string; detail?: string; hint?: string }
export type RepoFilter = 'all' | 'tracked' | 'problems'

export const HOOK_WORDS: Record<string, string> = {
  live: 'Webhook',
  waiting: 'Webhook, no delivery yet',
  pollingOnly: 'Polls, needs an admin',
  error: 'Webhook failed',
  unknown: 'No webhook, polls',
}
export const isLive = (h: Hook) => h.state === 'live' || h.state === 'waiting'
// A repair can help. A target that only polls needs an admin.
export const fixable = (h: Hook) => h.state === 'error' || h.state === 'unknown'

export type OwnerGroup = {
  login: string
  error: string | undefined
  all: boolean // the new repos of the owner are tracked too
  tracked: number
  total: number
  repos: { repo: string; tracked: boolean; hook: Hook | undefined }[]
}

// The groups that the filter and the text leave. A group with no row stays when it has an error.
export function ownerGroups(
  owners: Owner[],
  hooks: Hook[],
  orgs: string[],
  filter: RepoFilter,
  text: string,
): OwnerGroup[] {
  const hookOf = new Map(hooks.map((h) => [h.target.toLowerCase(), h]))
  return owners.flatMap((o) => {
    const rows = (o.repos ?? []).map((r) => ({ ...r, hook: hookOf.get(r.repo.toLowerCase()) }))
    const repos = rows.filter(
      (r) =>
        hasWords(text, r.repo) &&
        (filter === 'all' || (filter === 'tracked' ? r.tracked : !!r.hook && !isLive(r.hook))),
    )
    const keep = repos.length > 0 || (!text.trim() && !!o.error)
    if (!keep) return []
    return {
      login: o.id,
      error: o.error,
      all: orgs.some((org) => org.toLowerCase() === o.id.toLowerCase()),
      tracked: rows.filter((r) => r.tracked).length,
      total: rows.length,
      repos,
    }
  })
}

// The text of the filter, when it names a repository that no owner lists.
export function addable(owners: Owner[], tracked: string[], text: string): string | undefined {
  const name = text.trim()
  if (!/^[\w.-]+\/[\w.-]+$/.test(name)) return undefined
  const known = [...tracked, ...owners.flatMap((o) => (o.repos ?? []).map((r) => r.repo))]
  return known.some((r) => r.toLowerCase() === name.toLowerCase()) ? undefined : name
}

export type Inputs = Record<string, { value: string } | undefined>

// Sends the form of a vendor account. Each secret field is empty before the call.
export async function saveAccount(
  kind: VendorKind,
  inputs: Inputs,
  replacing: string | undefined,
  send: (args: object) => Promise<unknown>,
): Promise<void> {
  const values: Record<string, string> = {}
  let token = ''
  for (const field of kind.fields) {
    const input = inputs[field.key]
    if (!input) continue
    if (field.kind === 'secret') {
      token = input.value
      input.value = ''
    } else if (input.value.trim()) values[field.key] = input.value.trim()
  }
  await send({
    provider: kind.provider,
    values,
    ...(token && { token }),
    ...(replacing && { replacing }),
  })
}

export const LOG_STEP = 200
export const LOG_MAX = 2000
export type LogFilter = 'all' | 'warn' | 'error'

export type LogSource = 'all' | 'daemon' | 'web'

// The daemon has no filter for its own lines only, so the page hides the web lines (inSource).
export function logQuery(level: LogFilter, source: LogSource, q: string, limit: number) {
  return {
    level: level === 'all' ? undefined : level,
    source: source === 'web' ? source : undefined,
    q: q || undefined,
    limit,
  }
}

export function inSource(lines: LogLine[], source: LogSource): LogLine[] {
  return source === 'daemon' ? lines.filter((l) => l.attrs?.source !== 'web') : lines
}

// A line of a web page also shows its failure, so the user does not open each line.
export function lineText({ message, attrs }: LogLine): string {
  if (attrs?.source !== 'web') return message
  const failure = attrs.status ? [attrs.call, attrs.status] : [attrs.err]
  return [message, ...failure].filter(Boolean).join(' ')
}

const attrText = (line: LogLine) =>
  Object.entries(line.attrs ?? {})
    .map(([k, v]) => `${k}=${v}`)
    .join(' ')

export function logText(lines: LogLine[]): string {
  return lines
    .map((l) => [l.at, l.level.toUpperCase(), l.message, attrText(l)].filter(Boolean).join(' '))
    .join('\n')
}

// A key for each line that stays when the window of lines moves.
export function keyed(lines: LogLine[]): { key: string; line: LogLine }[] {
  const seen = new Map<string, number>()
  return lines.map((line) => {
    const base = `${line.at} ${line.message} ${attrText(line)}`
    const n = seen.get(base) ?? 0
    seen.set(base, n + 1)
    return { key: `${base} ${n}`, line }
  })
}

// The chips of "Alert for", in this order.
export const REQUESTS: { value: AlertRequest; label: string }[] = [
  { value: 'permission', label: 'Approvals' },
  { value: 'question', label: 'Questions' },
  { value: 'plan', label: 'Plan approvals' },
  { value: 'turnQuestion', label: 'Questions at the end of a turn' },
  { value: 'verifyQueue', label: 'Stuck Verify queue' },
]

const TITLES: Record<AlertRequest, string> = {
  permission: 'Approval',
  question: 'Question',
  plan: 'Plan approval',
  turnQuestion: 'Question at turn end',
  verifyQueue: 'Stuck Verify queue',
}

export const requestTitle = (r: AlertHistoryRow): string =>
  (TITLES[r.request] ?? r.request) + (r.agent === 'helper' ? ' (helper agent)' : '')

// What happened with one alert. channels gives the kind of each channel id.
export function alertResult(r: AlertHistoryRow, now: number, channels: Record<string, string>): string {
  const min = (ms: number) => `${Math.max(1, Math.round(ms / 60_000))} min`
  const started = Date.parse(r.startedAt)
  const answered = (a: { channel: string; status: number }) =>
    `${channels[a.channel] ?? 'the channel'} answered ${a.status}`
  if (r.state === 'waiting') return `Waits for ${min(now - started)}`
  if (r.state === 'held') return 'Held: no recent report from the machines'
  if (r.state === 'sent') {
    const tries = r.attempts ?? []
    const bad = tries.find((a) => a.status < 200 || a.status >= 300)
    if (bad) return `Sent after a new try: ${answered(bad)}`
    return `Sent after ${min((r.sentAt ? Date.parse(r.sentAt) : now) - started)}`
  }
  const end = r.endedAt ? Date.parse(r.endedAt) : now
  const waited = min(r.waitedSec === undefined ? end - started : r.waitedSec * 1000)
  const last = r.attempts?.at(-1)
  const why: Record<NonNullable<AlertHistoryRow['reason']>, string> = {
    answered: `answered after ${waited}`,
    newPrompt: `new prompt after ${waited}`,
    agentContinued: 'the agent continued',
    sessionEnded: 'session ended',
    sessionGone: r.request === 'verifyQueue' ? 'the queue is clear' : 'session is gone',
    alertsOff: 'alerts were off',
    requestOff: 'this kind of request is off',
    notPaid: 'the plan has no alerts',
    noChannel: 'no channel',
    beforeOn: 'the wait started before alerts went on',
    failed: last ? answered(last) : 'the send failed',
  }
  return r.reason ? `Not sent: ${why[r.reason]}` : 'Not sent'
}

// The data of backup.status. It has no wire type.
export type BackupStatus = {
  folder: string
  lastGood?: string
  items: number
  files: number
  fault?: string
  faultAt?: string
  lost?: number // files of the last good copy with no bytes
}

// "today, 3:04 AM" or "Dec 23, 3:04 AM".
export function backupWhen(iso: string, now: Date): string {
  const at = new Date(iso)
  const day =
    at.toDateString() === now.toDateString()
      ? 'today'
      : at.toLocaleDateString('en-US', { month: 'short', day: 'numeric' })
  return `${day}, ${at.toLocaleTimeString('en-US', { hour: 'numeric', minute: '2-digit' })}`
}

const counted = (n: number, what: string) => `${n.toLocaleString('en-US')} ${what}${n === 1 ? '' : 's'}`

const capital = (s: string) => s.charAt(0).toUpperCase() + s.slice(1)

export function lastCopy({ lastGood, items, files, lost }: BackupStatus, now: Date): string {
  if (!lastGood) return 'No copy yet.'
  const rest = lost ? `Files with no bytes: ${lost}.` : 'Each file of the copy opened.'
  const counts = `with ${counted(items, 'ticket')} and ${counted(files, 'file')}`
  return `${capital(backupWhen(lastGood, now))}, ${counts}. ${rest}`
}

export function backupFault({ fault = '', folder }: BackupStatus): string {
  if (fault.startsWith('backup: the folder is not there')) {
    return `The folder ${folder} is not there. Connect the disk, then select "Back up now".`
  }
  return `${capital(fault.replace(/^backup: /, ''))}. Select "Back up now" to try again.`
}

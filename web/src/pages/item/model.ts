// The pure logic of the item page.
import type { AgentSpan, AgentTimePage, AgentTimeSplit } from '../../api/wire/agent-span'
import type { DaemonSession } from '../../api/wire/daemon'
import type { Event } from '../../api/wire/event'
import type { ReviewSummary } from '../../api/wire/review'
import type { RunbookRun, RunState, StepRun, StepState } from '../../api/wire/runbook'
import type { TokenCounts } from '../../api/wire/token-usage'
import type { ItemDeleted, ItemView, NeedsRow, RefusedChange, SubItemRow, Unsent } from '../../api/wire/work'
import type { StatusKind } from '../../ui/StatusGlyph'

export type MainButton = { label: string } & ({ to: string } | { action: string; args: object })

export type Facing = {
  needs: NeedsRow[] // the rows of the key
  sessions: DaemonSession[] // the sessions of the key
  planPending: boolean
  sessionTab: boolean // a page of the item shows the session
}

const LIVE = new Set(['starting', 'working', 'waiting', 'limited'])
const ASKS = new Set(['question', 'permission', 'needsInput'])

// The one main button: the first thing that waits for the user, else the next step of the work.
export function mainButton(item: ItemView, f: Facing): MainButton | undefined {
  const ask = f.needs.find((r) => ASKS.has(r.kind))
  if (ask) return { label: 'Answer', to: ask.page }
  const live = f.sessions.find((s) => LIVE.has(s.state))
  if (live) return { label: 'Open session', to: sessionPage(item.key, f.sessionTab, live.id) }
  const review = f.needs.find((r) => r.kind === 'review')
  if (review) return { label: 'Review', to: review.page }
  if (f.planPending) return { label: 'Read the plan', to: `item/${item.key}/plan` }
  if (item.group === 'done') return undefined
  return planPart(item.body)
    ? { label: 'Start', action: 'session.start', args: { key: item.key } }
    : { label: 'Plan it', action: 'session.plan', args: { keys: [item.key] } }
}

// A plan review that the user has to approve.
export const planWaits = (s: ReviewSummary): boolean => s.state === 'ready' && !s.approval

export function sessionPage(key: string, sessionTab: boolean, session: string): string {
  return sessionTab ? `item/${key}/session` : `session/${encodeURIComponent(session)}`
}

// The text below the heading "Technical plan", up to the next heading of level 1 or 2.
export function planPart(body = ''): string {
  const out: string[] = []
  let inside = false
  let fence = false
  for (const line of body.split('\n')) {
    if (/^\s*(```|~~~)/.test(line)) fence = !fence
    else if (!fence && /^##?\s/.test(line)) {
      if (inside) break
      inside = /^##\s+technical plan\s*$/i.test(line.trim())
      continue
    }
    if (inside) out.push(line)
  }
  return out.join('\n').trim()
}

export const openSubs = (subs: SubItemRow[]): number => subs.filter((s) => !s.done).length

// The rules of a parent: a done parent with open sub-items, or a parent whose last sub-item ended.
export function parentRule(item: ItemView): 'doneWithOpen' | 'canClose' | undefined {
  if (!item.subItems.length) return undefined
  const open = openSubs(item.subItems)
  if (item.group === 'done') return open ? 'doneWithOpen' : undefined
  return open ? undefined : 'canClose'
}

export function stepper(key: string, siblings: SubItemRow[] = []) {
  const i = siblings.findIndex((s) => s.key === key)
  if (i < 0) return undefined
  return { n: i + 1, of: siblings.length, prev: siblings[i - 1]?.key, next: siblings[i + 1]?.key }
}

// The text that "Tell the agent" sends.
export function checkReport(steps: { text: string }[], ticks: ReadonlySet<number>, failure = ''): string {
  const passed = steps.filter((_, i) => ticks.has(i)).length
  const lines = [`Manual check: ${passed} of ${steps.length} pass.`]
  for (const [i, s] of steps.entries()) lines.push(`- [${ticks.has(i) ? 'x' : ' '}] ${s.text}`)
  if (failure) lines.push(`Failure: ${failure}`)
  return lines.join('\n')
}

export function duration(ms: number): string {
  const min = Math.round(ms / 60_000)
  if (min < 1) return ms > 0 ? `${Math.max(1, Math.round(ms / 1000))} s` : '0 min'
  if (min < 60) return `${min} min`
  return `${Math.floor(min / 60)} h ${min % 60} min`
}

export function compact(n: number): string {
  if (n < 1000) return String(n)
  if (n < 999_950) return `${Math.round(n / 100) / 10} k`
  return `${Math.round(n / 100_000) / 10} M`
}

export const dayTime = (at: string | number): string =>
  new Date(at).toLocaleString(undefined, {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  })

// Usage

export const tokenTotal = (t: TokenCounts): number =>
  t.input + t.output + t.cacheRead + t.cacheWrite5m + t.cacheWrite1h

// The share of one member of the work on the epic itself.
export function epicShare(amount: number, members: number): number {
  return members > 0 ? Math.round((amount / members) * 100) / 100 : 0
}

export const percent = (part: number, all: number): number => (all > 0 ? (part / all) * 100 : 0)

// The first day of the usage query: one day before the item started, else one year.
export function usageSince(createdAt: string | undefined, now: Date): string {
  const at = createdAt ? new Date(createdAt) : new Date(now.getTime() - 364 * 86_400_000)
  return new Date(at.getTime() - 86_400_000).toISOString().slice(0, 10)
}

// Time

export type TimePart = { id: string; label: string; ms: number; state: StatusKind }

export const active = (t: AgentTimeSplit): number => t.model + t.machine + t.remote + t.tool

// Four parts: a test run and a wait for a Verify slot are programs on a machine. The rest is the agent.
export function timeParts(page: Pick<AgentTimePage, 'total' | 'machine'>): TimePart[] {
  const sub = (name: string) => page.machine.reduce((sum, m) => sum + (m.sub === name ? m.ms : 0), 0)
  const test = sub('test')
  const slot = sub('queue')
  return [
    { id: 'agent', label: 'Agent', ms: Math.max(0, active(page.total) - test - slot), state: 'run' },
    { id: 'you', label: 'Waits for you', ms: page.total.you, state: 'you' },
    { id: 'test', label: 'Tests', ms: test, state: 'pass' },
    { id: 'slot', label: 'Waits for a slot', ms: slot, state: 'queue' },
  ]
}

export type Turn = {
  id: string
  session: string
  subagent: string
  turn: number
  from: number
  to: number
  work: number
  you: number
}

const WORK = new Set(['model', 'machine', 'remote', 'tool'])

function addSpan(turns: Map<string, Turn>, s: AgentSpan): void {
  if (s.turn === undefined) return
  const id = `${s.session}:${s.subagent ?? ''}:${s.turn}`
  const from = Date.parse(s.start)
  const to = Date.parse(s.end)
  let t = turns.get(id)
  if (!t) {
    t = { id, session: s.session, subagent: s.subagent ?? '', turn: s.turn, from, to, work: 0, you: 0 }
    turns.set(id, t)
  }
  t.from = Math.min(t.from, from)
  t.to = Math.max(t.to, to)
  if (s.kind === 'you') t.you += to - from
  else if (WORK.has(s.kind)) t.work += to - from
}

// The turns of the spans, the newest first.
export function turnsOf(spans: AgentSpan[]): Turn[] {
  const turns = new Map<string, Turn>()
  for (const s of spans) addSpan(turns, s)
  return [...turns.values()].sort((a, b) => b.from - a.from)
}

// Timeline

export const SOURCES = [
  { value: 'all', label: 'All' },
  { value: 'tracker', label: 'Tracker' },
  { value: 'github', label: 'GitHub' },
  { value: 'agents', label: 'Agents' },
  { value: 'oversire', label: 'OverSire' },
] as const
export type Source = (typeof SOURCES)[number]['value']

const PREFIXES: [Source, string[]][] = [
  ['tracker', ['item.created', 'item.updated', 'item.state_changed', 'item.attachment_added']],
  ['tracker', ['item.link_added', 'item.archived', 'item.deleted', 'item.restored']],
  ['tracker', ['comment.', 'epic.', 'intake.', 'artifact.', 'vendor.call']],
  ['github', ['git.', 'ci.', 'pr.', 'release.']],
  ['agents', ['session.claimed', 'session.started', 'session.ended', 'session.account_set', 'turn.']],
  ['agents', ['wait.', 'worker.', 'subagent.', 'context.', 'conduct.', 'groom.', 'sweep.', 'review.ready']],
]

export function sourceOf(kind: string): Exclude<Source, 'all'> {
  const found = PREFIXES.find(([, list]) =>
    list.some((p) => kind === p || (p.endsWith('.') && kind.startsWith(p))),
  )
  return (found?.[0] as Exclude<Source, 'all'> | undefined) ?? 'oversire'
}

export type LaneSpan = { from: number; to: number; kind: 'work' | 'wait' | 'other' }
export type ItemLane = { key: string; spans: LaneSpan[] }

const OPENS: Record<string, 'work' | 'wait'> = { 'turn.started': 'work', 'wait.started': 'wait' }
const CLOSES: Record<string, ('work' | 'wait')[]> = {
  'turn.ended': ['work'],
  'turn.interrupted': ['work'],
  'wait.ended': ['wait'],
  'session.ended': ['work', 'wait'],
}

// The line of one item: its turns as work, its waits, and a mark for each other event. An open span ends now.
export function laneSpans(events: Event[], now: number, mark: number): LaneSpan[] {
  const open = new Map<string, number>()
  const spans: LaneSpan[] = []
  const close = (kind: LaneSpan['kind'], session: string, to: number) => {
    const from = open.get(`${kind}:${session}`)
    if (from === undefined) return
    spans.push({ from, to, kind })
    open.delete(`${kind}:${session}`)
  }
  for (const e of [...events].sort((a, b) => Date.parse(a.at) - Date.parse(b.at))) {
    const at = Date.parse(e.at)
    const session = e.session ?? ''
    const opens = OPENS[e.kind]
    const closes = CLOSES[e.kind]
    if (opens && !open.has(`${opens}:${session}`)) open.set(`${opens}:${session}`, at)
    for (const kind of closes ?? []) close(kind, session, at)
    if (!opens && !closes) spans.push({ from: at, to: at + mark, kind: 'other' })
  }
  for (const [id, from] of open) spans.push({ from, to: now, kind: id.startsWith('wait') ? 'wait' : 'work' })
  return spans
}

// One line for each item of the tree, the item of the page first, all on one time range.
export function lanes(key: string, events: Event[], now: number) {
  const times = events.map((e) => Date.parse(e.at))
  const from = Math.min(...times, now)
  const mark = Math.max(1, (now - from) / 200)
  const keys = [...new Set([key, ...events.flatMap((e) => (e.item ? [e.item] : []))])]
  const rows: ItemLane[] = keys.map((k) => ({
    key: k,
    spans: laneSpans(
      events.filter((e) => (e.item ?? key) === k),
      now,
      mark,
    ),
  }))
  return { from, to: now, rows: rows.filter((r) => r.spans.length) }
}

// Runbook

export const STEP_LOOK: Record<StepState, { state: StatusKind; word: string }> = {
  waits: { state: 'wait', word: 'Waits' },
  starting: { state: 'run', word: 'Starts' },
  working: { state: 'run', word: 'Works' },
  asks: { state: 'you', word: 'Asks' },
  pass: { state: 'pass', word: 'Passed' },
  gaps: { state: 'warn', word: 'Found gaps' },
  done: { state: 'pass', word: 'Done' },
  skipped: { state: 'stop', word: 'Skipped' },
  blocked: { state: 'fail', word: 'Blocked' },
  ended: { state: 'warn', word: 'Ended with no result' },
  failed: { state: 'fail', word: 'Failed' },
}

export type StepAct = 'done' | 'pass' | 'gaps' | 'retry' | 'skip'

const OPEN_STEP = new Set<StepState>(['working', 'asks', 'ended', 'blocked'])
const AGAIN = new Set<StepState>(['blocked', 'ended', 'failed', 'gaps'])
const OVER = new Set<StepState>(['pass', 'done', 'skipped'])

// The actions of one step. A review step has two verdicts. The daemon refuses what the run cannot take.
// A run holds only the steps that started. Each other step of its runbook waits.
export const stepRows = ({ runbook, steps }: Pick<RunbookRun, 'runbook' | 'steps'>): StepRun[] =>
  runbook.steps.flatMap((s) => {
    const rounds = steps.filter((r) => r.step === s.id)
    return rounds.length ? rounds : [{ step: s.id, round: 1, state: 'waits' as const }]
  })

export function stepActs(state: StepState, review: boolean): StepAct[] {
  const verdicts: StepAct[] = review ? ['pass', 'gaps'] : ['done']
  return [
    ...(OPEN_STEP.has(state) ? verdicts : []),
    ...(AGAIN.has(state) ? (['retry'] as const) : []),
    ...(OVER.has(state) ? [] : (['skip'] as const)),
  ]
}

export function runActs(state: RunState): ('approve' | 'pause' | 'resume' | 'stop')[] {
  if (state === 'gate') return ['approve', 'stop']
  if (state === 'running') return ['pause', 'stop']
  if (state === 'paused') return ['resume', 'stop']
  return state === 'failed' ? ['stop'] : []
}

// "claude b3641c90" is the harness and the session of the agent that wrote for a person.
export function agentName(agent: string): string {
  const harness = agent.split(' ')[0] ?? ''
  if (harness === 'agent' || harness === 'mcp') return 'an agent'
  return harness.charAt(0).toUpperCase() + harness.slice(1)
}

export function deletedText({ at, by, agent, until }: ItemDeleted, now: Date): string {
  const day = (iso: string) => new Date(iso).toLocaleDateString('en-US', { month: 'short', day: 'numeric' })
  const when = new Date(at).toDateString() === now.toDateString() ? 'today' : `on ${day(at)}`
  const who = by ? ` by ${by}${agent ? ` with ${agentName(agent)}` : ''}` : ''
  return `Deleted ${when}${who}. You can restore it until ${day(until)}, with its comments, files and relations.`
}

// The words of a ticket that an editor started from. A ticket with no revision has no guard.
export type Base = { revision?: number | undefined; title: string; body?: string | undefined }

export const baseOf = ({ revision, title, body }: ItemView): Base => ({ revision, title, body })

export const newerText = (base: Base, now: Base): boolean =>
  !!base.revision &&
  now.revision !== base.revision &&
  (now.title !== base.title || (now.body ?? '') !== (base.body ?? ''))

// Changes that the tracker does not have yet

export type UnsentField =
  | 'status'
  | 'priority'
  | 'assignees'
  | 'labels'
  | 'title'
  | 'body'
  | 'parent'
  | 'startDate'
  | 'dueDate'
  | 'estimate'

// The name of the tracker, when it does not have the field yet.
export const unsentAt = (unsent: Unsent | undefined, field: UnsentField): string | undefined =>
  unsent?.fields?.includes(field) ? unsent.tracker : undefined

export const waitingTitle = ({ count, tracker }: Unsent): string =>
  `${count} ${count === 1 ? 'change is' : 'changes are'} not in ${tracker} yet`

// The time of the oldest change, and of the next try. A time of a different day has its date.
export function waitingLine({ since, nextTry }: Unsent, now: Date): string {
  const out: string[] = []
  if (since) {
    const at = new Date(since)
    const today = at.toDateString() === now.toDateString()
    const time = () => at.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })
    out.push(`Since ${today ? time() : dayTime(since)}.`)
  }
  if (nextTry) {
    const left = Date.parse(nextTry) - now.getTime()
    out.push(left > 0 ? `Next try in ${duration(left)}.` : 'It tries now.')
  }
  return out.join(' ')
}

export const refusedTitle = (tracker: string): string => `${tracker} refused a change`

export const refusedLine = ({ text, now }: RefusedChange): string =>
  now ? `Change: ${text}. ${now}` : `Change: ${text}.`

// The titles of the boxes. They have no time, so the countdown is silent.
const boxTitles = (u: Unsent | undefined): string =>
  u
    ? [
        ...(u.count > 0 ? [waitingTitle(u)] : []),
        ...(u.refused ?? []).map((r) => `${refusedTitle(u.tracker)}: ${r.text}`),
      ].join('. ')
    : ''

// What the live region tells when a box comes, changes or goes. Undefined when the boxes are the same.
export function unsentNews(was: Unsent | undefined, now: Unsent | undefined): string | undefined {
  const text = boxTitles(now)
  if (text === boxTitles(was)) return undefined
  return text || `No change waits for ${was?.tracker}`
}

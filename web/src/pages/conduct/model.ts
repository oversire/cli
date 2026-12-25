// What the conductor run page and the Start a run dialog show, from the run and the form.
import type { ConductPreview, ConductRun, ConductScope, ConductWorker } from '../../api/wire/conduct'
import type { TokenCounts } from '../../api/wire/token-usage'
import type { StatusKind } from '../../ui/StatusGlyph'
import type { StripBlock, StripLane } from '../../ui/stripLayout'

const time = (at: string) => new Date(at).getTime()

export const clock = (at: string | number) =>
  new Date(at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })

export function plural(n: number, word: string): string {
  return `${n} ${word}${n === 1 ? '' : 's'}`
}

export const isOpen = (run: ConductRun) => run.state !== 'done' && run.state !== 'stopped'

// A blocker stays until its ticket is merged or skipped.
const ended = (t: ConductWorker) => t.state === 'merged' || t.state === 'skipped'

function blockers(run: ConductRun, t: ConductWorker): string[] {
  const left = t.blockers.filter((key) => !run.tickets.some((b) => b.key === key && ended(b)))
  return [...left, ...t.external]
}

const holdsSlot = (t: ConductWorker) =>
  t.state === 'starting' || t.state === 'working' || t.state === 'parked'

// The part of its work that a working ticket is at.
function step(t: ConductWorker): string {
  const note = t.note?.toLowerCase() ?? ''
  if (note.includes('test')) return 'tests'
  return note.includes('shot') ? 'shots' : 'implement'
}

export function ticketState(run: ConductRun, t: ConductWorker): { state: StatusKind; word: string } {
  switch (t.state) {
    case 'open': {
      const waits = blockers(run, t)
      return { state: 'queue', word: waits.length ? `Waits ${waits.join(', ')}` : 'Ready' }
    }
    case 'starting':
      return { state: 'run', word: 'Starting' }
    case 'working':
      return { state: 'run', word: `In work · ${step(t)}` }
    case 'parked':
      return { state: 'wait', word: t.until ? `Parked until ${clock(t.until)}` : 'Parked' }
    case 'reported':
      return { state: 'wait', word: 'Merge gate' }
    case 'blocked':
      return { state: 'you', word: 'Blocked' }
    case 'merged':
      return { state: 'pass', word: 'Merged' }
    default:
      return { state: 'stop', word: 'Skipped' }
  }
}

export function tokenCount(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`
  return n >= 1000 ? `${Math.round(n / 1000)}k` : String(n)
}

const used = (c: TokenCounts | undefined) => (c ? c.input + c.output : 0)

// The step, the account, the tokens and the time of a ticket.
export function ticketLine(run: ConductRun, t: ConductWorker, now: number): string {
  const parts = [ticketState(run, t).word]
  if (t.account) parts.push(t.account)
  if (used(t.tokens)) parts.push(`${tokenCount(used(t.tokens))} tokens`)
  if (t.started) {
    const end = t.merged ?? t.reported ?? run.ended
    parts.push(`${Math.max(0, Math.round(((end ? time(end) : now) - time(t.started)) / 60_000))} min`)
  }
  return parts.join(' · ')
}

export function counts(run: ConductRun) {
  const of = (keep: (t: ConductWorker) => boolean) => run.tickets.filter(keep).length
  return {
    total: run.tickets.length,
    merged: of((t) => t.state === 'merged'),
    busy: of(holdsSlot),
    gate: of((t) => t.state === 'reported'),
    left: of((t) => !ended(t)),
  }
}

export function runTitle(run: ConductRun): string {
  const c = counts(run)
  return `${c.merged} of ${plural(c.total, 'ticket')} merged`
}

// The one line that answers when the run ends, or why it does not go on.
export function runAnswer(run: ConductRun): string {
  if (run.state === 'done') return run.ended ? `Done at ${clock(run.ended)}.` : 'Done.'
  if (run.state === 'stopped') return run.reason ?? 'Stopped.'
  if (run.state === 'finishing') return 'Gate 3 runs.'
  if (run.state === 'waiting') return run.reason ?? 'The run waits.'
  if (run.state === 'paused') return `${run.reason ?? 'Paused.'} The workers that run go on.`
  const { busy, gate } = counts(run)
  const now = `${plural(busy, 'worker')} ${busy === 1 ? 'writes' : 'write'} code, ${plural(gate, 'ticket')} in the merge gate.`
  return run.forecast
    ? `${now} The run ends at about ${clock(run.forecast.done)}.`
    : `${now} No forecast until 3 tickets are merged.`
}

const MERGED = 'merged'

// The end of the block of a ticket. None while the ticket holds a slot.
function blockEnd(run: ConductRun, t: ConductWorker): number | undefined {
  if (holdsSlot(t) && !run.ended) return undefined
  return time(t.reported ?? t.merged ?? run.ended ?? run.updated)
}

// One lane for each worker slot, then the lane of the merges. A ticket takes the first lane that is free at its start.
export function workerStrip(run: ConductRun): { lanes: StripLane[]; blocks: StripBlock[] } {
  const free: number[] = Array.from({ length: run.slots }, () => 0) // the time from which a lane is free
  const blocks: StripBlock[] = []
  const started = run.tickets
    .filter((t) => t.started)
    .sort((a, b) => time(a.started ?? '') - time(b.started ?? ''))
  for (const t of started) {
    const start = time(t.started ?? '')
    const end = blockEnd(run, t)
    let lane = free.findIndex((from) => from <= start)
    if (lane < 0) lane = free.push(0) - 1
    free[lane] = end ?? Number.POSITIVE_INFINITY
    blocks.push({
      id: t.key,
      lane: `w${lane}`,
      start,
      end,
      usualEnd: end === undefined && run.forecast ? start + run.forecast.medianSec * 1000 : undefined,
      state: ticketState(run, t).state,
      label: `${t.key} ${t.title}`,
    })
  }
  for (const t of run.tickets) {
    if (!t.merged) continue
    const at = time(t.merged)
    blocks.push({
      id: `${MERGED}:${t.key}`,
      lane: MERGED,
      start: at,
      end: at,
      state: 'pass',
      label: `${t.key} merged`,
    })
  }
  const lanes = free.map((_, i) => ({ id: `w${i}`, label: `Worker ${i + 1}` }))
  return { lanes: [...lanes, { id: MERGED, label: 'Merged' }], blocks }
}

export const blockKey = (id: string) => id.replace(`${MERGED}:`, '')

// The tickets that can start, each with why it does not yet, and the number that wait on a blocker.
export function upNext(run: ConductRun): {
  ready: { key: string; title: string; why: string }[]
  waits: number
} {
  const open = run.tickets.filter((t) => t.state === 'open')
  const { busy } = counts(run)
  let why = 'starts at the next step of the conductor'
  if (run.state === 'paused') why = 'the run is paused'
  else if (busy >= run.slots) why = 'waits for a slot'
  else if (run.forecast && run.forecast.allowed <= busy) why = 'the pace holds the new starts'
  const ready = open.filter((t) => blockers(run, t).length === 0)
  return { ready: ready.map((t) => ({ key: t.key, title: t.title, why })), waits: open.length - ready.length }
}

export function gateLines(run: ConductRun): string[] {
  const tests = run.tickets.flatMap((t) => t.report?.tests ?? [])
  const sum = (of: { passed: number; failed: number }[], key: 'passed' | 'failed') =>
    of.reduce((n, t) => n + t[key], 0)
  const lines = [`Worker · localized tests · ${sum(tests, 'passed')} passed, ${sum(tests, 'failed')} failed`]

  const last = run.tickets
    .flatMap((t) => (t.merge?.gate ? [{ key: t.key, at: t.merge.at, gate: t.merge.gate }] : []))
    .sort((a, b) => time(b.at) - time(a.at))[0]
  const mode = {
    touched: 'gate 2 after merges that touch merged files',
    each: 'gate 2 after each merge',
    off: 'gate 2 is off',
  }[run.gates.merge]
  if (last) {
    const n = sum(last.gate.runs, 'passed') + sum(last.gate.runs, 'failed')
    lines.push(`Merge · gate 2 ${last.gate.state} after ${last.key} · ${plural(n, 'test')}`)
  } else lines.push(`Merge · ${mode}`)

  const gate = run.finish?.gate
  if (gate) {
    const n = sum(gate.runs, 'passed') + sum(gate.runs, 'failed')
    lines.push(`Finish · gate 3 ${gate.state} · ${plural(n, 'test')}`)
    return lines
  }
  const extra = run.gates.extra.length ? ` and ${plural(run.gates.extra.length, 'extra check')}` : ''
  const then = run.gates.finish === 'merge' ? 'a merge to main' : 'a stop for you'
  const { left, total } = counts(run)
  const waits = left ? ` · waits for ${left} of ${plural(total, 'ticket')}` : ''
  lines.push(`Finish · gate 3: impacted tests of all suites${extra}, then ${then}${waits}`)
  return lines
}

// The parts of the run that used tokens. The conductor has the tokens that no worker has.
export function tokenLine(run: ConductRun): string | undefined {
  const total = used(run.tokens)
  if (!run.tokens || !total) return undefined
  const workers = run.tickets.reduce((n, t) => n + used(t.tokens), 0)
  const share = Math.round((workers / total) * 100)
  return `${tokenCount(run.tokens.input)} in + ${tokenCount(run.tokens.output)} out, no cache reads · conductor ${100 - share} % · workers ${share} %`
}

export function needs(run: ConductRun): { key?: string; text: string }[] {
  const out: { key?: string; text: string }[] = []
  if ((run.state === 'paused' || run.state === 'waiting') && run.reason) out.push({ text: run.reason })
  for (const t of run.tickets)
    if (t.state === 'blocked') out.push({ key: t.key, text: t.note ?? 'The worker is blocked.' })
  return out
}

export function scopeName(s: ConductScope): { to: string; label: string } {
  return s.kind === 'epic'
    ? { to: `epic/${s.project}/${s.shortId ?? s.epic}`, label: `epic ${s.shortId ?? s.epic}` }
    : { to: `item/${s.key}`, label: s.key ?? s.item }
}

export type Form = {
  scope: string // an item key, an epic, or PROJECT/epic
  machine: string
  harness: string
  model: string
  workers: 'subagent' | 'session'
  agent: string
  workerMachines: string[]
  slots: number
  repos: string
  gateMerge: 'touched' | 'each' | 'off'
  finish: 'merge' | 'stop'
  checks: string // one REPO:CMD on each line
}

export function newForm(query: URLSearchParams): Form {
  return {
    scope: query.get('key') ?? query.get('epic') ?? '',
    machine: '',
    harness: '',
    model: '',
    workers: 'subagent',
    agent: '',
    workerMachines: [],
    slots: 4,
    repos: '',
    gateMerge: 'touched',
    finish: 'merge',
    checks: '',
  }
}

export function parseScope(text: string): { key: string } | { epic: string; project?: string } | undefined {
  const ref = text.trim()
  if (!ref) return undefined
  if (/^[a-z][a-z0-9]*-\d+$/i.test(ref)) return { key: ref.toUpperCase() }
  const [project, epic] = ref.split('/', 2)
  return epic ? { project: project ?? '', epic } : { epic: ref }
}

// The args of conduct.preview and conduct.start. None without a scope.
export function startArgs(f: Form): Record<string, unknown> | undefined {
  const scope = parseScope(f.scope)
  if (!scope) return undefined
  const session = f.workers === 'session'
  const split = (text: string, by: RegExp) =>
    text
      .split(by)
      .map((s) => s.trim())
      .filter(Boolean)
  return {
    ...scope,
    machine: f.machine,
    conductor: f.harness && f.model.trim() ? `${f.harness}:${f.model.trim()}` : f.harness,
    workers: f.workers,
    agent: session ? f.agent : '',
    workerMachines: session ? f.workerMachines.filter((m) => m !== f.machine) : [],
    slots: f.slots,
    repos: split(f.repos, /[,\s]+/),
    gateMerge: f.gateMerge,
    finish: f.finish,
    finishCheck: split(f.checks, /\n/),
  }
}

// The plan of the preview, as terms and values.
export function previewFacts(p: ConductPreview): { term: string; value: string }[] {
  const run = p.run
  let scope = plural(run.tickets.length, 'ticket')
  if (run.scope.kind === 'epic') {
    const parents = new Set(run.tickets.map((t) => t.parent).filter(Boolean))
    scope = `${plural(run.tickets.length, 'leaf ticket')} in ${plural(parents.size, 'parent')}`
  }
  const sessions = run.agent ? `sessions of ${run.agent}` : 'worker sessions'
  const workers = run.workers === 'session' ? sessions : 'subagents of the conductor'
  return [
    { term: 'Scope', value: `${run.scope.title} · ${scope} · ${run.repos.join(', ')}` },
    { term: 'Branch', value: `${run.branch} from main in each repo` },
    { term: 'Run on', value: `${run.machine} · ${workers}` },
    { term: 'Pace', value: p.hold ? p.hold.text : `pace allows ${p.allowed} now` },
    { term: 'Forecast', value: run.forecast?.text ?? 'No forecast until 3 tickets are merged.' },
  ]
}

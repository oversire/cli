// The lanes of the strips: the parts of one run, and the slots of the machines now.
import type { CIRunView } from '../../api/wire/ci'
import type { VerifyMachine, VerifyRun, VerifySpan } from '../../api/wire/verify-run'
import type { StatusKind } from '../../ui/StatusGlyph'
import type { StripBlock, StripLane, StripMark, StripRange } from '../../ui/stripLayout'
import { ciItem, repoName, time, verifyItem } from './model'

const SPAN_STATE: Record<VerifySpan['state'], StatusKind> = {
  running: 'run',
  passed: 'pass',
  cached: 'idle',
  failed: 'fail',
  skipped: 'stop',
}

// Puts each block, in the order of its start, in the lowest lane that is free. It gives the count of lanes.
function greedy<T extends { start: number; end?: number | undefined }>(
  blocks: T[],
  place: (block: T, lane: number) => void,
): number {
  const ends: number[] = []
  for (const b of [...blocks].sort((a, b) => a.start - b.start)) {
    const free = ends.findIndex((end) => end <= b.start)
    const lane = free < 0 ? ends.length : free
    ends[lane] = b.end ?? Number.POSITIVE_INFINITY
    place(b, lane)
  }
  return ends.length
}

// The strip cuts a label at its end, so the last one gets room.
export const stripRange = (from: number, to: number) => ({ from, to: to + (to - from) / 16 })

export type Parts =
  | {
      kind: 'strip'
      lanes: StripLane[]
      blocks: StripBlock[]
      range: StripRange
      marks: StripMark[]
      note?: string
    }
  | { kind: 'cells' }
  | { kind: 'bar' }

const laneOf = (n: number): StripLane => ({ id: `${n}`, label: `Lane ${n + 1}` })

function block(span: VerifySpan, start: number, end: number | undefined, lane: number): StripBlock {
  return { id: span.name, lane: `${lane}`, start, end, state: SPAN_STATE[span.state], label: span.name }
}

// The blocks of the spans that have a start.
function timed(spans: VerifySpan[]): { blocks: StripBlock[]; lanes: number } {
  const known = spans.flatMap((s): { span: VerifySpan; start: number; end: number | undefined }[] => {
    const start = time(s.startedAt)
    if (start === undefined) return []
    if (s.state === 'running') return [{ span: s, start, end: undefined }]
    return s.durationMs === undefined ? [] : [{ span: s, start, end: start + s.durationMs }]
  })
  const blocks: StripBlock[] = []
  const lanes = greedy(known, (k, lane) => blocks.push(block(k.span, k.start, k.end, lane)))
  return { blocks, lanes }
}

// The spans with a duration only: packed from the run start into as many lanes as their sum needs.
function packed(spans: VerifySpan[], from: number, elapsed: number, first: number) {
  const rest = spans.filter((s) => !s.startedAt && s.durationMs !== undefined)
  const sum = rest.reduce((all, s) => all + (s.durationMs ?? 0), 0)
  const count = rest.length ? Math.max(1, Math.ceil(sum / Math.max(1, elapsed))) : 0
  const ends: number[] = Array.from({ length: count }, () => from)
  const blocks = rest.map((s) => {
    const lane = ends.indexOf(Math.min(...ends))
    const start = ends[lane] ?? from
    ends[lane] = start + (s.durationMs ?? 0)
    return block(s, start, ends[lane], first + lane)
  })
  return { blocks, lanes: count }
}

// The strip of a run that started. None when no span has a time.
function stripOf(run: VerifyRun, spans: VerifySpan[], from: number, now: number): Parts | undefined {
  const end = time(run.endedAt) ?? now
  const known = timed(spans)
  const rest = packed(spans, from, end - from, known.lanes)
  const blocks = [...known.blocks, ...rest.blocks]
  if (!blocks.length) return undefined
  const usual = run.usualMs === undefined ? undefined : from + run.usualMs
  const to = Math.max(end, usual ?? 0, ...blocks.map((b) => b.end ?? now))
  return {
    kind: 'strip',
    lanes: Array.from({ length: known.lanes + rest.lanes }, (_, i) => laneOf(i)),
    blocks,
    range: stripRange(from, to),
    marks: usual === undefined ? [] : [{ at: usual, label: 'Usual end' }],
    ...(rest.lanes ? { note: 'The start times are not known.' } : {}),
  }
}

export function partStrip(run: VerifyRun, spans: VerifySpan[], now: number): Parts {
  const from = time(run.startedAt)
  const strip = from === undefined ? undefined : stripOf(run, spans, from, now)
  if (strip) return strip
  return spans.length || run.selection?.units?.length ? { kind: 'cells' } : { kind: 'bar' }
}

export type LiveStrip = { lanes: StripLane[]; blocks: StripBlock[] }

const RECENT = 15 * 60_000 // an ended run stays on its lane for this time

// The blocks of one machine and its lanes: one for each slot.
function slots(name: string, machine: VerifyMachine | undefined, runs: VerifyRun[], now: number): LiveStrip {
  const shown = runs.flatMap((r) => {
    const start = time(r.startedAt)
    const end = time(r.endedAt)
    if (r.machine !== name || r.state === 'queued' || start === undefined) return []
    if (r.state !== 'running' && (end === undefined || end < now - RECENT)) return []
    return [{ run: r, start, end: r.state === 'running' ? undefined : end }]
  })
  const blocks: StripBlock[] = []
  const used = greedy(shown, (s, lane) => {
    const usual = s.run.usualMs === undefined ? undefined : s.start + s.run.usualMs
    blocks.push({
      id: verifyItem(s.run).id,
      lane: `${name}:${lane}`,
      start: s.start,
      end: s.end,
      usualEnd: usual,
      state: verifyItem(s.run).mark.state,
      label: `${s.run.command || s.run.tool} · ${repoName(s.run.repo)}`,
    })
  })
  const busy = shown.filter((s) => s.end === undefined).length
  const total = machine?.load?.slots ?? Math.max(1, busy)
  const count = Math.max(used, machine?.online === false ? 1 : total)
  const head =
    machine?.online === false ? 'offline' : `${busy} of ${total === 1 ? '1 slot' : `${total} slots`}`
  const lanes = Array.from({ length: count }, (_, i) => ({
    id: `${name}:${i}`,
    label: i ? `${name} · slot ${i + 1}` : `${name} · ${head}`,
  }))
  return { lanes, blocks }
}

export function liveStrip(
  machines: VerifyMachine[],
  runs: VerifyRun[],
  ci: CIRunView[],
  now: number,
): LiveStrip {
  const names = [
    ...new Set([
      ...machines.map((m) => m.machine),
      ...runs.filter((r) => r.state === 'running').map((r) => r.machine),
    ]),
  ]
  const out: LiveStrip = { lanes: [], blocks: [] }
  for (const name of names) {
    const one = slots(
      name,
      machines.find((m) => m.machine === name),
      runs,
      now,
    )
    out.lanes.push(...one.lanes)
    out.blocks.push(...one.blocks)
  }
  for (const run of ci.filter((r) => r.status === 'in_progress')) {
    const item = ciItem(run)
    const start = time(run.startedAt) ?? now
    out.lanes.push({ id: item.id, label: 'GitHub' })
    out.blocks.push({
      id: item.id,
      lane: item.id,
      start,
      usualEnd: run.etaS ? start + run.etaS * 1000 : undefined,
      state: 'run',
      label: `${run.workflow || run.name} · ${repoName(item.repo)}`,
    })
  }
  return out
}

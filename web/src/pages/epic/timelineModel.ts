// The pure part of the Timeline tab, and the time axis of the charts.
import type { Event } from '../../api/wire/event'
import type { EpicMember } from '../../api/wire/work'
import type { StatusKind } from '../../ui/StatusGlyph'
import { grouped } from '../plan/layout'
import { day } from './model'

export type Who = 'you' | 'agents' | 'git' | 'ci' | 'system'

export type TimelineRow = {
  id: number // the seq of its first event: a fold keeps its row when it grows
  at: string
  who: Who
  kind: string
  state: StatusKind
  word: string
  text: string
  items: string[]
  actor: string
  bad?: number // the failed test runs of a fold
}

type Look = Pick<TimelineRow, 'who' | 'word' | 'state' | 'actor'>

const agent = (word: string, state: StatusKind = 'idle'): Look => ({
  who: 'agents',
  word,
  state,
  actor: 'Agent',
})
const made = (word: string, state: StatusKind = 'idle'): Look => ({
  who: 'system',
  word,
  state,
  actor: 'Agent',
})
const SYSTEM: Look = { who: 'system', word: 'System', state: 'idle', actor: 'OverSire' }
const YOU: Look = { who: 'you', word: 'You', state: 'you', actor: 'You' }

// The kind of the event sets the words of its row.
const LOOKS: Record<string, Look> = {
  'wait.started': agent('Asks you', 'you'),
  'comment.created': agent('Comment'),
  'review.ready': agent('Ready', 'plan'),
  'artifact.published': agent('File'),
  'item.attachment_added': agent('File'),
  'item.shipped': { who: 'git', word: 'Merged', state: 'pass', actor: 'Agent' },
  'git.push': { who: 'git', word: 'Pushed', state: 'pass', actor: 'git' },
  'ci.completed': { who: 'ci', word: 'CI passed', state: 'pass', actor: 'CI' },
  'verify.run.ended': { who: 'ci', word: 'Tests', state: 'pass', actor: 'Agents' },
  'ci.rerun': SYSTEM,
  'alert.sent': SYSTEM,
  'approval.allowed': SYSTEM,
  'verify.run.stalled': SYSTEM,
  'epic.created': made('Epic', 'plan'),
  'item.created': made('New item'),
  'epic.item_added': made('Added'),
  'epic.item_removed': made('Removed'),
}

// The state changes give the work spans of the lanes, and no row.
export const TIMELINE_KINDS = [...Object.keys(LOOKS), 'prompt.submitted', 'wait.ended', 'item.state_changed']

// The words of a CI run depend on its result. A run that did not pass or fail has no row.
function ciLook(conclusion: unknown): Look | undefined {
  if (conclusion === 'success') return LOOKS['ci.completed']
  if (conclusion !== 'failure' && conclusion !== 'timed_out') return undefined
  return { who: 'ci', word: 'CI failed', state: 'fail', actor: 'CI' }
}

// A prompt or an answer of a person. A prompt that starts with a tag is a text of the harness.
function yours(e: Event): boolean {
  if (e.actorType !== 'human') return false
  if (e.kind === 'wait.ended') return e.payload?.cause === 'answer'
  return !/^\s*[<[]/.test(String(e.payload?.text ?? e.summary))
}

function look(e: Event): Look | undefined {
  if (e.kind === 'prompt.submitted' || e.kind === 'wait.ended') return yours(e) ? YOU : undefined
  if (e.kind === 'ci.completed') return ciLook(e.payload?.conclusion)
  return LOOKS[e.kind]
}

const HOUR = 3_600_000
const MINUTE = 60_000

type Fold = { each: 'item' | 'epic'; text(texts: string[], bad: number): string }

// The rows of these kinds with less than one hour between two of them are one row.
const FOLDS: Record<string, Fold> = {
  'verify.run.ended': {
    each: 'item',
    text: (t, bad) =>
      `${t.length} test ${t.length === 1 ? 'run' : 'runs'}, ${bad ? `${bad} failed` : 'all passed'}`,
  },
  'git.push': {
    each: 'item',
    text: (t) =>
      t.length === 1
        ? (t[0] ?? '')
        : new Set(t).size === 1
          ? `${t[0]}, ${t.length} times`
          : `${t.length} pushes`,
  },
  'item.created': {
    each: 'epic',
    text: (t) => (t.length === 1 ? (t[0] ?? '') : `Made ${t.length} items`),
  },
  'epic.item_added': {
    each: 'epic',
    text: (t) => (t.length === 1 ? (t[0] ?? '') : `Added ${t.length} items to the epic`),
  },
}

const oldestFirst = (events: Event[]) =>
  [...events].sort((a, b) => Date.parse(a.at) - Date.parse(b.at) || a.seq - b.seq)

// The list while it grows: a row of a fold takes the next events of its kind.
class Rows {
  private rows: TimelineRow[] = []
  private open = new Map<string, { row: TimelineRow; last: number; texts: string[] }>()

  add(e: Event, seen: Look, items: string[]) {
    const fold = FOLDS[e.kind]
    const group = `${e.kind} ${fold?.each === 'item' ? e.item : ''}`
    const failed = e.kind === 'verify.run.ended' && e.payload?.state === 'failed' ? 1 : 0
    const at = Date.parse(e.at)
    const into = this.open.get(group)
    if (fold && into && at - into.last < HOUR) {
      into.last = at
      into.texts.push(e.summary)
      const { row } = into
      row.at = e.at
      row.items = [...new Set([...row.items, ...items])]
      row.bad = (row.bad ?? 0) + failed
      row.text = fold.text(into.texts, row.bad)
      if (row.bad) row.state = 'warn'
      return
    }
    const text = fold?.text([e.summary], failed) || e.summary || e.kind
    const row: TimelineRow = { ...seen, id: e.seq, at: e.at, kind: e.kind, text, items, bad: failed }
    if (failed) row.state = 'warn'
    this.rows.push(row)
    if (fold) this.open.set(group, { row, last: at, texts: [e.summary] })
  }

  newestFirst(): TimelineRow[] {
    return this.rows.sort((a, b) => Date.parse(b.at) - Date.parse(a.at) || b.id - a.id)
  }
}

// An item that was made in the epic has one row, and the row of a merge says more than its comment.
function repeats(events: Event[]): (e: Event) => boolean {
  const born = new Set(events.filter((e) => e.kind === 'item.created').map((e) => e.item))
  const merged = grouped(
    events.filter((e) => e.kind === 'item.shipped'),
    (e) => e.item,
  )
  return (e) => {
    if (e.kind === 'epic.item_added') return born.has(e.item)
    if (e.kind !== 'comment.created' || e.summary.trim() !== 'Merged.') return false
    return !!merged.get(e.item)?.some((m) => Math.abs(Date.parse(m.at) - Date.parse(e.at)) < HOUR)
  }
}

// The rows of the list, the newest first.
export function rows(events: Event[], epicKey: string): TimelineRow[] {
  const out = new Rows()
  const repeated = repeats(events)
  for (const e of oldestFirst(events)) {
    const seen = look(e)
    if (seen && !repeated(e)) out.add(e, seen, e.item && e.item !== epicKey ? [e.item] : [])
  }
  return out.newestFirst()
}

export type MarkKind = 'merged' | 'fail' | 'you' | 'ask'
export type Mark = { at: number; kind: MarkKind; item: string }
export type Span = { from: number; to: number }
export type Lane = { key?: string; title: string; spans: Span[]; marks: Mark[] }

function markKind(e: Event): MarkKind | undefined {
  if (e.kind === 'item.shipped') return 'merged'
  if (e.kind === 'wait.started') return 'ask'
  const seen = look(e)
  if (seen === YOU) return 'you'
  return seen?.state === 'fail' ? 'fail' : undefined
}

// Spans with less than `apart` between them are one.
function join(spans: Span[], apart: number): Span[] {
  const out: Span[] = []
  for (const s of [...spans].sort((a, b) => a.from - b.from)) {
    const last = out.at(-1)
    if (last && s.from - last.to < apart) last.to = Math.max(last.to, s.to)
    else out.push({ ...s })
  }
  return out
}

const CLOSED = new Set(['completed', 'cancelled'])

// The spans of the items: from the start of the work to its end, or to now.
function workSpans(events: Event[], now: number): (Span & { item: string })[] {
  const out: (Span & { item: string })[] = []
  const started = new Map<string, number>()
  for (const e of events) {
    if (e.kind !== 'item.state_changed' || !e.item) continue
    const group = String(e.payload?.group)
    const from = started.get(e.item)
    if (group === 'started') started.set(e.item, from ?? Date.parse(e.at))
    else if (CLOSED.has(group) && from !== undefined) {
      out.push({ item: e.item, from, to: Date.parse(e.at) })
      started.delete(e.item)
    }
  }
  for (const [item, from] of started) out.push({ item, from, to: now })
  return out
}

// One lane for each parent item with its sub-items, then one for the items with no parent.
export function lanes(events: Event[], members: EpicMember[], epicKey: string, now: number): Lane[] {
  const inEpic = new Set(members.map((m) => m.key))
  const sorted = oldestFirst(events)
  const parent = new Map<string, string>()
  for (const e of sorted)
    if (e.item && inEpic.has(e.item) && e.parentItem && e.parentItem !== epicKey)
      parent.set(e.item, e.parentItem)
  const parents = new Set(parent.values())
  const counted = (item: string) => inEpic.has(item) || parents.has(item)

  const found = new Map<string, { spans: Span[]; marks: Mark[] }>()
  const laneOf = (item: string) => {
    const key = parents.has(item) ? item : (parent.get(item) ?? '')
    const lane = found.get(key) ?? { spans: [], marks: [] }
    found.set(key, lane)
    return lane
  }
  for (const { item, from, to } of workSpans(sorted, now))
    if (counted(item)) laneOf(item).spans.push({ from, to })
  for (const e of sorted) {
    const kind = e.item && counted(e.item) ? markKind(e) : undefined
    if (kind && e.item) laneOf(e.item).marks.push({ at: Date.parse(e.at), kind, item: e.item })
  }

  const title = new Map(members.map((m) => [m.key, m.title]))
  const first = (l: Lane) => Math.min(...l.spans.map((s) => s.from), ...l.marks.map((m) => m.at))
  return [...found]
    .map(
      ([key, l]): Lane => ({
        ...(key && { key }),
        title: key ? (title.get(key) ?? '') : 'Items with no parent',
        spans: join(l.spans, 5 * MINUTE),
        marks: l.marks,
      }),
    )
    .sort((a, b) => Number(!a.key) - Number(!b.key) || first(a) - first(b))
}

export type Gap = { x: number; w: number; ms: number }
export type Scale = { from: number; to: number; x(at: number): number; gaps: Gap[] } // x and w are 0 to 1

const GAP = 0.012 // the width of a gap on the axis
const EMPTY = 40 * MINUTE

// The axis of the lanes. With `cut`, a time with no work and no mark is a narrow gap.
export function scale(lanes: Lane[], cut: boolean): Scale {
  const busy = lanes.flatMap((l) => [...l.spans, ...l.marks.map((m) => ({ from: m.at, to: m.at }))])
  const on = join(busy, EMPTY + 1)
  const from = on[0]?.from ?? 0
  const to = on.at(-1)?.to ?? from
  const empty = cut ? on.slice(1).map((s, i) => ({ from: on[i]?.to ?? from, to: s.from })) : []
  const w = Math.min(GAP, 0.5 / (empty.length || 1))
  const lost = empty.reduce((sum, g) => sum + g.to - g.from, 0)
  const perMs = (1 - empty.length * w) / Math.max(1, to - from - lost)
  let skipped = 0
  const gaps = empty.map((g, i) => {
    const x = (g.from - from - skipped) * perMs + i * w
    skipped += g.to - g.from
    return { x, w, ms: g.to - g.from }
  })
  const x = (at: number) => {
    let before = 0
    let passed = 0
    for (const g of empty) {
      if (at <= g.from) break
      if (at < g.to) return (gaps[passed]?.x ?? 0) + w / 2
      before += g.to - g.from
      passed++
    }
    return (at - from - before) * perMs + passed * w
  }
  return { from, to, x, gaps }
}

const STEPS = [1, 3, 6, 12, 24, 168] // hours
const APART = 50 // px between two labels

export type Tick = { x: number; label: string; day: boolean }

// The labels of the axis. The first label of a new day shows the date.
export function ticks(scale: Scale, width: number): Tick[] {
  const lost = scale.gaps.reduce((sum, g) => sum + g.ms, 0)
  const room = width * (1 - scale.gaps.reduce((sum, g) => sum + g.w, 0))
  const perMs = room / Math.max(1, scale.to - scale.from - lost)
  // A short time has no label at a step of 7 days: there the days stay, and the near ones go.
  const short = scale.to - scale.from < 14 * 24 * HOUR
  const hours = STEPS.find((h) => h * HOUR * perMs >= APART || (h === 24 && short)) ?? 168
  const out: Tick[] = []
  let last: { px: number; date: string } | undefined
  const at = new Date(scale.from)
  at.setHours(0, 0, 0, 0)
  for (; at.getTime() <= scale.to; advance(at, hours)) {
    if (at.getTime() < scale.from) continue
    const x = scale.x(at.getTime())
    const px = x * width
    if (last && px - last.px < APART) continue
    if (scale.gaps.some((g) => x > g.x && x < g.x + g.w)) continue
    const date = at.toDateString()
    const newDay = at.getHours() === 0 || (!!last && last.date !== date)
    out.push({ x, label: newDay ? day(at.toISOString()) : at.toTimeString().slice(0, 5), day: newDay })
    last = { px, date }
  }
  return out
}

// Local time, so a change to summer time does not move the labels.
function advance(at: Date, hours: number) {
  if (hours < 24) at.setHours(at.getHours() + hours)
  else at.setDate(at.getDate() + hours / 24)
}

export type Placed = { kind: MarkKind; x: number; at: number; n: number; items: string[] } // x in px

const NEAR = 17 // px: marks of one kind that are this near are one mark
const DRAWN: MarkKind[] = ['merged', 'fail', 'ask', 'you']

export function place(marks: Mark[], scale: Scale, width: number): Placed[] {
  return DRAWN.flatMap((kind) => {
    const groups: { first: number; xs: number[]; marks: Mark[] }[] = []
    for (const mark of marks.filter((m) => m.kind === kind).sort((a, b) => a.at - b.at)) {
      const x = scale.x(mark.at) * width
      const last = groups.at(-1)
      if (last && x - last.first <= NEAR) {
        last.xs.push(x)
        last.marks.push(mark)
      } else groups.push({ first: x, xs: [x], marks: [mark] })
    }
    return groups.map((g): Placed => {
      const mean = g.xs.reduce((a, b) => a + b, 0) / g.xs.length
      return {
        kind,
        // A mark at an end stays in the chart.
        x: Math.max(9, Math.min(width - 9, mean)),
        at: g.marks[0]?.at ?? 0,
        n: g.marks.length,
        items: [...new Set(g.marks.map((m) => m.item))],
      }
    })
  })
}

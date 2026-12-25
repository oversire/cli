// The rows, the ticks and the bars of the timeline. A port of the timeline of the app. A day is counted from the
// Monday of the first week that shows.
import type { PlanEpic, PlanItem } from '../../api/wire/plan'
import { daysBetween, isOpen, keyOrder, slotOf } from './layout'
import { addDays, count, dateLabel, type PlanModel } from './mapModel'

export type Zoom = 'days' | 'weeks'
export const DAY_WIDTH: Record<Zoom, number> = { days: 20, weeks: 9 }

export type Bar = { from: number; length: number }
export type EpicRow = {
  kind: 'epic'
  id: string
  name: string
  progress?: { done: number; total: number; late: number } // not for "No epic"
  due?: { day: number; label: string } // the day after the due date
  open: boolean // the items show
  bar?: Bar
}
export type ItemRow = { kind: 'item'; key: string; bar: Bar; slack: number; critical: boolean }
export type TimelineRows = {
  days: number
  today: number
  ticks: { day: number; label: string }[] // each Monday
  rows: (EpicRow | ItemRow)[]
}

type Slots = Map<string, { start: number; end: number }>

const stateRank = (i: PlanItem): number =>
  ({ input: 0, working: 1, ready: 2, waits: 2, nospec: 3, done: 4 })[i.state]

// The open items of each epic, then those with no epic, in the order of their start.
function groups(model: PlanModel, slots: Slots): { epic: PlanEpic | undefined; items: PlanItem[] }[] {
  const { plan } = model
  const known = new Set(plan.epics.map((e) => e.id))
  const start = (i: PlanItem) => slots.get(i.key)?.start ?? 0
  return [...plan.epics, undefined].map((epic) => ({
    epic,
    items: plan.items
      .filter((i) => slots.has(i.key) && (epic ? i.epic === epic.id : !known.has(i.epic)))
      .sort((a, b) => start(a) - start(b) || stateRank(a) - stateRank(b) || keyOrder(a.key, b.key)),
  }))
}

// The bar from the first start of the items to their last end.
function span(items: PlanItem[], slots: Slots, first: number): Bar | undefined {
  const own = items.flatMap((i) => slots.get(i.key) ?? [])
  if (!own.length) return undefined
  const from = Math.min(...own.map((s) => s.start))
  return { from: from - first, length: Math.max(...own.map((s) => s.end)) - from }
}

function itemRows(items: PlanItem[], slots: Slots, first: number): ItemRow[] {
  return items.flatMap((i) => {
    const bar = span([i], slots, first)
    return bar ? [{ kind: 'item', key: i.key, bar, slack: i.slack ?? 0, critical: i.critical }] : []
  })
}

export function timelineRows(model: PlanModel, folded: ReadonlySet<string>): TimelineRows {
  const { plan } = model
  const slots: Slots = new Map(plan.items.filter(isOpen).map((i) => [i.key, slotOf(plan, i)]))
  const due = (e: PlanEpic) => (e.due ? daysBetween(plan.start, e.due) + 1 : 0)
  // The first day is a Monday, at least two weeks before today and not after the first start.
  const early = Math.min(-14, ...[...slots.values()].map((s) => s.start))
  const first = early - ((new Date(addDays(plan.start, early)).getUTCDay() + 6) % 7)
  const last = Math.max(0, ...[...slots.values()].map((s) => s.end), ...plan.epics.map(due))
  const days = Math.ceil(Math.max(63, last + 14 - first) / 7) * 7

  const rows = groups(model, slots).flatMap(({ epic, items }): TimelineRows['rows'] => {
    if (!epic && !items.length) return []
    const id = epic?.id ?? 'none'
    const open = !folded.has(id)
    const row: EpicRow = { kind: 'epic', id, name: epic?.name ?? 'No epic', open }
    if (epic) row.progress = { done: epic.done, total: epic.total, late: Math.max(0, epic.late) }
    if (epic?.due) row.due = { day: due(epic) - first, label: dateLabel(epic.due) }
    const bar = span(items, slots, first)
    if (bar) row.bar = bar
    return [row, ...(open ? itemRows(items, slots, first) : [])]
  })

  const ticks = Array.from({ length: days / 7 }, (_, week) => ({
    day: week * 7,
    label: dateLabel(addDays(plan.start, first + week * 7)),
  }))
  return { days, today: -first, ticks, rows }
}

// The text below the name of an epic.
export function epicSub({ progress }: EpicRow): string {
  if (!progress) return ''
  const { done, total, late } = progress
  return late ? `${done}/${total} · ▲ ${late}d late` : `${done}/${total}`
}

// What a screen reader says for a row.
export function rowLabel(model: PlanModel, row: EpicRow | ItemRow): string {
  if (row.kind === 'item') {
    const slack = row.critical ? 'sets the end' : `${count(row.slack, 'day')} of slack`
    return `${row.key}, ${model.title(row.key)}, ${model.span(row.key)}, ${slack}`
  }
  const parts = [row.name]
  if (row.progress) parts.push(`${row.progress.done} of ${row.progress.total} done`)
  if (row.progress?.late) parts.push(`${count(row.progress.late, 'day')} late`)
  if (row.due) parts.push(`due ${row.due.label}`)
  return parts.join(', ')
}

// The place of each open item on the map: a lane, a day column and a row. A port of PlanMapLayout of the app.
import type { PlanItem, ProjectPlan } from '../../api/wire/plan'

export type Grouping = 'epics' | 'one'

// A lane id is 'other' (items of other projects), an epic id, 'none' (no epic) or 'all' (one graph).
export type Lane = { id: string; keys: string[]; rows: number }
export type Place = { lane: string; day: number; row: number; outside: boolean }
export type Layout = { lanes: Lane[]; places: Map<string, Place>; days: number }

// The values of a list, by their key. The target of the build has no Map.groupBy.
export function grouped<K, V>(values: V[], key: (v: V) => K): Map<K, V[]> {
  const out = new Map<K, V[]>()
  for (const v of values) {
    const k = key(v)
    const list = out.get(k)
    if (list) list.push(v)
    else out.set(k, [v])
  }
  return out
}

// The days from one date to another. Both are yyyy-mm-dd.
export const daysBetween = (from: string, to: string): number =>
  Math.round((Date.parse(to) - Date.parse(from)) / 86_400_000)

export const projectOf = (key: string): string => key.slice(0, key.lastIndexOf('-'))

const number = (key: string): number => Number(key.slice(key.lastIndexOf('-') + 1))

export const keyOrder = (a: string, b: string): number =>
  projectOf(a).localeCompare(projectOf(b)) || number(a) - number(b) || a.localeCompare(b)

export const isOpen = (i: PlanItem): boolean => i.state !== 'done'

// The first day of an item, and the first day after it. Today is day 0.
export function slotOf(plan: ProjectPlan, i: PlanItem): { start: number; end: number } {
  const start = i.start ? daysBetween(plan.start, i.start) : 0
  return { start, end: i.end ? daysBetween(plan.start, i.end) + 1 : start + i.days }
}

// An outside blocker sits `step` days before the first item that it blocks. An outside dependent sits at the last end
// of its blockers. No day is before today.
function outsideDays(plan: ProjectPlan, open: PlanItem[], step: number): Map<string, number> {
  const own = new Set(plan.items.map((i) => i.key))
  const blocker = new Map<string, number>()
  const dependent = new Map<string, number>()
  for (const i of open) {
    const slot = slotOf(plan, i)
    for (const x of i.external) blocker.set(x, Math.min(blocker.get(x) ?? Infinity, slot.start - step))
    for (const x of i.dependents.filter((d) => !own.has(d)))
      dependent.set(x, Math.max(dependent.get(x) ?? 0, slot.end))
  }
  const keys = [...blocker.keys(), ...dependent.keys()]
  return new Map(keys.map((k) => [k, Math.max(0, blocker.get(k) ?? 0, dependent.get(k) ?? 0)]))
}

// Takes the free row nearest to the mean. A tie takes the lower row.
function takeNearest(used: Set<number>, mean: number): number {
  const top = Math.max(0, ...used, Math.ceil(mean)) + 1
  let best = -1
  for (let row = 0; row <= top; row++)
    if (!used.has(row) && (best < 0 || Math.abs(row - mean) < Math.abs(best - mean))) best = row
  used.add(best)
  return best
}

// Takes the first free row that has `room` free rows below it.
function takeFirst(used: Set<number>, room = 0): number {
  let row = 0
  while (Array.from({ length: room + 1 }, (_, n) => row + n).some((r) => used.has(r))) row++
  used.add(row)
  return row
}

// The lanes are 'other' when an outside key exists, then one for each epic with an open item, then 'none'.
// Rows, for each lane and day: an item with blockers in the lane takes the free row nearest to their mean row. Then
// each item with dependents takes the first free row with room below it. Then each other item takes the first free
// row. Ties: critical first, then epic order, then key order.
export function layout(plan: ProjectPlan, grouping: Grouping, step = 2): Layout {
  const items = new Map(plan.items.map((i) => [i.key, i]))
  const open = plan.items.filter(isOpen)
  const outside = outsideDays(plan, open, step)
  const epicRank = new Map(plan.epics.map((e, n) => [e.id, n]))
  const epicOf = (i: PlanItem) => (epicRank.has(i.epic) ? i.epic : 'none')
  const laneOf = (key: string): string | undefined => {
    if (outside.has(key)) return 'other'
    const i = items.get(key)
    if (!i || !isOpen(i)) return undefined
    return grouping === 'one' ? 'all' : epicOf(i)
  }
  const dayOf = (key: string): number => {
    const i = items.get(key)
    return outside.get(key) ?? (i ? Math.max(0, slotOf(plan, i).start) : 0)
  }
  const blockers = grouped(plan.edges, (e) => e.to)
  const dependents = grouped(plan.edges, (e) => e.from)
  const rank = (key: string) => epicRank.get(items.get(key)?.epic ?? '') ?? plan.epics.length
  const critical = (key: string) => Number(items.get(key)?.critical ?? false)
  const before = (a: string, b: string) => critical(b) - critical(a) || rank(a) - rank(b) || keyOrder(a, b)

  const ids = outside.size ? ['other'] : []
  if (grouping === 'one') ids.push(...(open.length ? ['all'] : []))
  else
    ids.push(...[...plan.epics.map((e) => e.id), 'none'].filter((id) => open.some((i) => epicOf(i) === id)))

  const places = new Map<string, Place>()
  const keys = [...new Set([...items.keys(), ...outside.keys()])].sort(keyOrder)
  const lanes = ids.map((id): Lane => {
    const columns = grouped(
      keys.filter((k) => laneOf(k) === id),
      dayOf,
    )
    const placed: string[] = []
    const taken = new Map<number, number[]>() // the rows of each day
    let rows = 0
    for (const [day, column] of [...columns].sort((a, b) => a[0] - b[0])) {
      // A node is wider than one day, so it also holds its row on the next day.
      const used = new Set(taken.get(day - 1))
      // The rows of the blockers that have a place in this lane before this day.
      const pull = (k: string): number[] =>
        (blockers.get(k) ?? []).flatMap(({ from }) => {
          const p = places.get(from)
          return p && p.lane === id && p.day < day ? [p.row] : []
        })
      const place = (k: string, row: number) => {
        places.set(k, { lane: id, day, row, outside: outside.has(k) })
        taken.set(day, [...(taken.get(day) ?? []), row])
        placed.push(k)
      }
      for (const k of column.filter((k) => pull(k).length).sort(before)) {
        const from = pull(k)
        place(k, takeNearest(used, from.reduce((a, b) => a + b, 0) / from.length))
      }
      const rest = column.filter((k) => !pull(k).length).sort(before)
      const room = (k: string) => (dependents.get(k) ?? []).filter((e) => laneOf(e.to) === id).length
      for (const k of rest.filter((k) => dependents.has(k))) place(k, takeFirst(used, room(k)))
      for (const k of rest.filter((k) => !dependents.has(k))) place(k, takeFirst(used))
      rows = Math.max(rows, ...(taken.get(day) ?? []).map((r) => r + 1))
    }
    const at = (k: string) => places.get(k) as Place
    placed.sort((a, b) => at(a).day - at(b).day || at(a).row - at(b).row)
    return { id, keys: placed, rows }
  })
  return { lanes, places, days: Math.max(1, daysBetween(plan.start, plan.end) + 1) }
}

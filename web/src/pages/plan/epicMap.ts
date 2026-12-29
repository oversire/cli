// The map of one epic: each column waits for the columns at its left. A port of the layout of the approved preview.
import type { PlanItem, PlanLink, ProjectPlan } from '../../api/wire/plan'
import type { EpicView } from '../../api/wire/work'
import { grouped } from './layout'
import type { MapDrawing, MapLine, MapNode } from './mapModel'

// The plan with all members of the epic, and with all their links, also those of the done items.
export function epicPlan(plan: ProjectPlan, epic: EpicView): ProjectPlan {
  const known = new Map(plan.items.map((i) => [i.key, i]))
  const up = grouped(epic.links ?? [], (l) => l.to)
  const down = grouped(epic.links ?? [], (l) => l.from)
  const members = new Map(
    epic.members.map((m): [string, PlanItem] => {
      const item: PlanItem = known.get(m.key) ?? {
        key: m.key,
        title: m.title,
        epic: epic.id,
        state: (m.state as PlanItem['state'] | undefined) ?? 'ready',
        blockers: [],
        dependents: [],
        external: [],
        days: 0,
        critical: false,
        noSpec: false,
        planning: false,
        started: false,
      }
      const blockers = [...new Set([...item.blockers, ...(up.get(m.key) ?? []).map((l) => l.from)])]
      const dependents = [...new Set([...item.dependents, ...(down.get(m.key) ?? []).map((l) => l.to)])]
      return [m.key, { ...item, blockers, dependents }]
    }),
  )
  const items = plan.items.map((i) => members.get(i.key) ?? i)
  return { ...plan, items: [...items, ...[...members.values()].filter((i) => !known.has(i.key))] }
}

const STEP = 128
const ROW = 30
const WIDE = 84
const HIGH = 24
const TRACK = 11 // the height of the place of a line between the nodes
const PAD = 16
const TOP = 14
const PASSES = 14

// A node, or the place where a line goes between the nodes of a column that it passes.
type Cell = { track: boolean; h: number; x: number; y: number; want: number; up: Cell[]; down: Cell[] }
type Part = { from: string; a: Cell; b: Cell; to: string[] }

const cell = (track: boolean): Cell => ({
  track,
  h: track ? TRACK : ROW,
  x: 0,
  y: 0,
  want: 0,
  up: [],
  down: [],
})

// The blockers and the dependents of each key. A link that closes a cycle is out.
function relations(keys: string[], links: PlanLink[]) {
  const up = new Map(keys.map((k) => [k, [] as string[]]))
  const down = new Map(keys.map((k) => [k, [] as string[]]))
  const next = grouped(links, (l) => l.from)
  const shut = new Map<string, boolean>() // false: the key is on the way to the current one
  const visit = (from: string) => {
    shut.set(from, false)
    for (const { to } of next.get(from) ?? []) {
      if (!up.has(to) || shut.get(to) === false) continue
      up.get(to)?.push(from)
      down.get(from)?.push(to)
      if (!shut.has(to)) visit(to)
    }
    shut.set(from, true)
  }
  for (const k of keys) if (!shut.has(k)) visit(k)
  return { up: (k: string) => up.get(k) ?? [], down: (k: string) => down.get(k) ?? [] }
}

// Moves each cell of a column near the mean of its neighbors on one side, with no overlap.
function settle(column: Cell[], side: 'up' | 'down', high: number) {
  for (const c of column) {
    const near = c[side].length ? c[side] : c[side === 'up' ? 'down' : 'up']
    c.want = near.length ? near.reduce((n, o) => n + o.y + o.h / 2, 0) / near.length - c.h / 2 : c.y
  }
  column.sort((a, b) => a.want - b.want)
  let top = 0
  for (const c of column) {
    c.y = Math.max(top, c.want)
    top = c.y + c.h
  }
  let end = high
  for (const c of [...column].reverse()) {
    if (c.y + c.h <= end) break
    c.y = end - c.h
    end = c.y
  }
}

function line({ from, a, b, to }: Part): MapLine {
  const mid = (c: Cell) => c.y + (c.track ? TRACK : HIGH) / 2
  const [x1, y1, x2, y2] = [a.x + WIDE, mid(a), b.track ? b.x : b.x - 5, mid(b)]
  const half = (x2 - x1) / 2
  const start = a.track ? `${a.x} ${y1}H${x1}` : `${x1} ${y1}`
  const d = `M${start}C${x1 + half} ${y1} ${x2 - half} ${y2} ${x2} ${y2}`
  return { from, to, d, kind: 'within', arrow: !b.track }
}

// The columns of the linked items, and the parts of their lines.
function columns(keys: string[], links: PlanLink[]) {
  const { up, down } = relations(keys, links)
  const depths = new Map<string, number>()
  const depth = (k: string): number => {
    const known = depths.get(k)
    if (known !== undefined) return known
    const d = 1 + Math.max(-1, ...up(k).map(depth))
    depths.set(k, d)
    return d
  }
  // An item with no blocker is one column before the first item that waits for it.
  const column = (k: string) => (up(k).length ? depth(k) : Math.max(0, Math.min(...down(k).map(depth)) - 1))
  const linked = keys.filter((k) => up(k).length || down(k).length)
  const cells = new Map(linked.map((k) => [k, cell(false)]))
  const of = (k: string) => cells.get(k) as Cell
  const cols: Cell[][] = Array.from({ length: Math.max(0, ...linked.map((k) => column(k) + 1)) }, () => [])
  for (const k of linked) cols[column(k)]?.push(of(k))
  const parts: Part[] = []
  const join = (from: string, a: Cell, b: Cell, to: string[]) => {
    a.down.push(b)
    b.up.push(a)
    parts.push({ from, a, b, to })
  }
  // A link to a far column has a track in each column between. All links of one item share it.
  for (const from of linked) {
    let last = of(from)
    const far = Math.max(...down(from).map(column))
    for (let i = column(from) + 1; i <= far; i++) {
      for (const to of down(from)) if (column(to) === i) join(from, last, of(to), [to])
      if (i === far) break
      const track = cell(true)
      cols[i]?.push(track)
      join(
        from,
        last,
        track,
        down(from).filter((to) => column(to) > i),
      )
      last = track
    }
  }
  return { cols, parts, cells, column }
}

// The items with no link are in a block below the other ones.
export function drawEpic(keys: string[], links: PlanLink[]): MapDrawing {
  const { cols, parts, cells, column } = columns(keys, links)
  for (const col of cols) {
    let y = 0
    for (const c of col) {
      c.y = y
      y += c.h
    }
  }
  const high = Math.max(0, ...cols.map((col) => col.reduce((n, c) => n + c.h, 0)))
  for (let pass = 0; pass < PASSES; pass++) {
    for (const col of cols) settle(col, 'up', high)
    for (const col of [...cols].reverse()) settle(col, 'down', high)
  }
  const all = cols.flat()
  const low = Math.min(...all.map((c) => c.y))
  for (const [i, col] of cols.entries())
    for (const c of col) {
      c.x = PAD + i * STEP
      c.y = Math.round(c.y - low) + TOP
    }
  const bottom = Math.max(0, ...all.map((c) => c.y + c.h))
  const alone = keys.filter((k) => !cells.has(k))
  const per = Math.max(7, cols.length)
  const node = (key: string, x: number, y: number, day: number): MapNode => ({
    key,
    x,
    y,
    w: WIDE,
    h: HIGH,
    day,
    lane: '',
    critical: false,
    outside: false,
  })
  const nodes = [
    ...[...cells].map(([k, c]) => node(k, c.x, c.y, column(k))),
    ...alone.map((k, i) => node(k, PAD + (i % per) * STEP, bottom + 44 + Math.floor(i / per) * ROW, i % per)),
  ].sort((a, b) => a.day - b.day || a.y - b.y)
  return {
    nodes,
    ...(alone.length ? { alone: { y: bottom + 18, count: alone.length } } : {}),
    lanes: [],
    lines: parts.map(line),
    ticks: [],
    days: 0,
    width: (alone.length ? per : cols.length) * STEP - 12,
    height: bottom + (alone.length ? 44 + Math.ceil(alone.length / per) * ROW : 0) + TOP,
  }
}

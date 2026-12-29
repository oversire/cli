// The map of a plan: the facts of each key, the words and the drawing of a project. The geometry is that of the
// approved preview. epicMap.ts draws the map of one epic.

import type { PlanExternal, PlanItem, ProjectPlan } from '../../api/wire/plan'
import { hasWords } from '../../shell/keys'
import type { StatusKind } from '../../ui/StatusGlyph'
import { isOpen, type Layout, projectOf, slotOf } from './layout'

export type Glyph = 'runs' | 'planning' | 'you' | 'ready' | 'waits' | 'input' | 'done' | 'outside'

export const GLYPHS: Record<Glyph, { state: StatusKind; word: string }> = {
  runs: { state: 'run', word: 'Runs' },
  planning: { state: 'plan', word: 'Planning' },
  you: { state: 'you', word: 'You work on it' },
  ready: { state: 'queue', word: 'Ready' },
  waits: { state: 'wait', word: 'Waits' },
  input: { state: 'warn', word: 'Needs your answer' },
  done: { state: 'pass', word: 'Done' },
  outside: { state: 'idle', word: 'Other project' },
}

export const dateLabel = (iso: string): string =>
  new Date(iso).toLocaleDateString('en-US', { month: 'short', day: 'numeric', timeZone: 'UTC' })

export const addDays = (iso: string, days: number): string =>
  new Date(Date.parse(iso) + days * 86_400_000).toISOString().slice(0, 10)

export const count = (n: number, word: string): string => `${n} ${word}${n === 1 ? '' : 's'}`

export class PlanModel {
  readonly items: Map<string, PlanItem>
  private readonly outside: Map<string, PlanExternal>
  private readonly up = new Map<string, string[]>()
  private readonly down = new Map<string, string[]>()
  private readonly rank: Map<string, number>

  constructor(readonly plan: ProjectPlan) {
    this.items = new Map(plan.items.map((i) => [i.key, i]))
    this.outside = new Map(plan.external.map((e) => [e.key, e]))
    this.rank = new Map(plan.items.map((i, n) => [i.key, n]))
    const link = (from: string, to: string) => {
      this.up.set(to, [...(this.up.get(to) ?? []), from])
      this.down.set(from, [...(this.down.get(from) ?? []), to])
    }
    for (const i of plan.items) {
      for (const b of [...i.blockers, ...i.external]) link(b, i.key)
      for (const d of i.dependents) if (!this.items.has(d)) link(i.key, d)
    }
  }

  get openCount(): number {
    return this.plan.items.filter(isOpen).length
  }

  // The keys that a key waits for, and the keys that wait for it. Each can be an item of another project.
  blockers = (key: string): string[] => this.up.get(key) ?? []
  dependents = (key: string): string[] => this.down.get(key) ?? []

  isOutside = (key: string): boolean => !this.items.has(key)

  title(key: string): string {
    return this.items.get(key)?.title ?? this.outside.get(key)?.title ?? ''
  }

  projectName(key: string): string {
    return this.outside.get(key)?.project || projectOf(key)
  }

  // The number of a key of this project, else the key.
  short(key: string): string {
    return projectOf(key) === this.plan.project ? key.slice(this.plan.project.length + 1) : key
  }

  critical(key: string): boolean {
    return this.items.get(key)?.critical ?? false
  }

  glyph(key: string): Glyph {
    const i = this.items.get(key)
    if (!i) return 'outside'
    if (i.state === 'done') return 'done'
    if (i.state === 'working') return 'runs'
    if (i.state === 'input') return 'input'
    if (i.planning) return 'planning'
    if (i.state === 'waits') return 'waits'
    return i.started ? 'you' : 'ready'
  }

  word(key: string): string {
    if (this.isOutside(key)) return this.outside.get(key)?.state || 'State not known'
    return GLYPHS[this.glyph(key)].word
  }

  span(key: string): string {
    const i = this.items.get(key)
    return i?.start && i.end ? `${dateLabel(i.start)} to ${dateLabel(i.end)}` : ''
  }

  // What a screen reader says for a node.
  spoken(key: string): string {
    const i = this.items.get(key)
    if (!i) {
      const o = this.outside.get(key)
      return `${key}, ${o?.title || 'item'}, ${this.projectName(key)}, ${o?.state || 'state unknown'}`
    }
    const before = this.blockers(key)
      .map((b) => this.short(b))
      .join(', ')
    const state = {
      runs: 'working',
      input: 'needs your answer',
      waits: `waits for ${before}`,
      planning: 'planning',
      you: 'started, no agent',
      ready: 'ready',
      done: before ? `done, waited for ${before}` : 'done',
      outside: '',
    }[this.glyph(key)]
    const parts = [key, i.title, state]
    if (i.state === 'nospec') parts.push('no spec')
    if (i.slack !== undefined)
      parts.push(this.span(key), i.critical ? 'critical' : `slack ${count(i.slack, 'day')}`)
    return parts.join(', ')
  }

  // What one day of delay does.
  slackNote(key: string): string {
    const i = this.items.get(key)
    if (!i) return 'An item of another project. The dates do not include it.'
    // A done item and an item that the plan does not date have no slack.
    if (i.state === 'done' || (i.slack === undefined && !i.critical)) return ''
    if (i.critical) return 'One day of delay here moves the end by one day.'
    const note = `${count(i.slack ?? 0, 'day')} of slack. A shorter delay does not move the end.`
    return i.external.length ? `${note} It also waits for another project.` : note
  }

  // The keys in the order of the map: by start day, then plan order. The items of other projects are last.
  inOrder(keys: Iterable<string>): string[] {
    const start = (k: string) => {
      const i = this.items.get(k)
      return i ? slotOf(this.plan, i).start : Number.MAX_SAFE_INTEGER
    }
    const rank = (k: string) => this.rank.get(k) ?? 0
    return [...new Set(keys)].sort((a, b) => start(a) - start(b) || rank(a) - rank(b) || a.localeCompare(b))
  }

  // The key, all items that it waits for and all items that wait for it, also through other items.
  chain(key: string): string[] {
    const direct = [key, ...this.blockers(key), ...this.dependents(key)]
    if (this.isOutside(key)) return this.inOrder(direct)
    return this.inOrder([...direct, ...this.reach(key, this.blockers), ...this.reach(key, this.dependents)])
  }

  // Is a link on a path to the key or from it? A link from a blocker of the key directly to a dependent is not.
  onPath(key: string): (from: string, to: string) => boolean {
    const side = (next: (k: string) => string[]) =>
      new Set([...next(key), ...(this.isOutside(key) ? [] : this.reach(key, next))])
    const up = side(this.blockers)
    const down = side(this.dependents)
    return (from, to) =>
      ((from === key || down.has(from)) && down.has(to)) || ((to === key || up.has(to)) && up.has(from))
  }

  private reach(key: string, next: (k: string) => string[]): Set<string> {
    const seen = new Set<string>()
    const stack = [key]
    for (let k = stack.pop(); k !== undefined; k = stack.pop()) {
      for (const n of next(k)) {
        if (seen.has(n) || this.isOutside(n)) continue
        seen.add(n)
        stack.push(n)
      }
    }
    return seen
  }

  matches(key: string, text: string): boolean {
    return hasWords(text, key, this.title(key))
  }

  // The node for an arrow key. Right goes to a dependent and Left to a blocker, critical first. Up and Down go in
  // the column. Left and Right of an item with no link go to the next column.
  next(nodes: MapNode[], key: string, dir: 'left' | 'right' | 'up' | 'down'): string | undefined {
    const from = nodes.find((n) => n.key === key)
    if (!from) return undefined
    if (dir === 'left' || dir === 'right') {
      const linked = new Set(dir === 'left' ? this.blockers(key) : this.dependents(key))
      const to = nodes
        .filter((n) => linked.has(n.key))
        .sort((a, b) => Number(b.critical) - Number(a.critical) || a.y - b.y)[0]?.key
      const drawn = new Set([...this.blockers(key), ...this.dependents(key)])
      if (to || nodes.some((n) => drawn.has(n.key))) return to
      const day = from.day + (dir === 'left' ? -1 : 1)
      return nodes
        .filter((n) => n.day === day)
        .sort((a, b) => Math.abs(a.y - from.y) - Math.abs(b.y - from.y))[0]?.key
    }
    const sign = dir === 'down' ? 1 : -1
    return nodes
      .filter((n) => n.day === from.day && (n.y - from.y) * sign > 0)
      .sort((a, b) => (a.y - b.y) * sign)[0]?.key
  }
}

// One day is 71 px: a column of two days holds a critical node.
export const DAY = 71
export const PAD = 16
const WIDTH = { critical: 118, small: 84, outside: 94 }
const HEIGHT = { critical: 62, small: 24 }
const ROW = 29
const TALL_ROW = 69
const LANE_HEAD = 28
const LANE_GAP = 8
const TICKS = 20

export type MapNode = {
  key: string
  x: number
  y: number
  w: number
  h: number
  day: number
  lane: string
  critical: boolean
  outside: boolean
}
export type MapLane = { id: string; name: string; count: string; note: string; y: number; open: boolean }
export type MapLine = {
  from: string
  to: string[] // a part of a long line can lead to more than one item
  d: string
  kind: 'critical' | 'within' | 'cross' | 'outside'
  arrow: boolean // the line ends at an item
}
export type MapTick = { key: string; x: number; y: number; runs: boolean }
export type MapDrawing = {
  nodes: MapNode[] // by day or column, then from the top
  alone?: { y: number; count: number } // the heading of the block of the items with no link
  lanes: MapLane[]
  lines: MapLine[] // the critical lines last
  ticks: MapTick[] // the items of the closed lanes
  days: number // 0: the columns are not days
  width: number
  height: number
}

// The lanes of one epic, and the items of other projects that have a link to it.
export function onlyEpic(model: PlanModel, l: Layout, epic: string): Layout {
  if (!epic) return l
  const own = new Set(model.plan.items.filter((i) => i.epic === epic).map((i) => i.key))
  const linked = (k: string) => [...model.blockers(k), ...model.dependents(k)].some((o) => own.has(o))
  const lanes = l.lanes.map((lane) => ({
    ...lane,
    keys: lane.keys.filter((k) => own.has(k) || (model.isOutside(k) && linked(k))),
  }))
  return { ...l, lanes: lanes.filter((lane) => lane.keys.length) }
}

// The lanes that start closed. A large plan shows the lanes of the critical path only.
export function startClosed(model: PlanModel, l: Layout): Set<string> {
  if (model.openCount <= 300) return new Set()
  return new Set(l.lanes.filter((lane) => !lane.keys.some((k) => model.critical(k))).map((lane) => lane.id))
}

function laneName(model: PlanModel, id: string): string {
  if (id === 'other') return 'Other projects'
  if (id === 'all') return 'All open items'
  return model.plan.epics.find((e) => e.id === id)?.name ?? 'No epic'
}

function laneNote(model: PlanModel, keys: string[]): string {
  const critical = keys.filter((k) => model.critical(k)).length
  if (critical) return `${critical} on the critical path`
  const slack = keys.map((k) => model.items.get(k)?.slack).filter((s) => s !== undefined)
  return slack.length ? `${count(Math.min(...slack), 'day')} of slack` : ''
}

function path(a: MapNode, b: MapNode, critical: boolean): string {
  const x1 = a.x + a.w
  const y1 = a.y + a.h / 2
  const x2 = b.x - (critical ? 7 : 5)
  const y2 = b.y + b.h / 2
  // A long line in one row goes below the nodes between.
  if (y1 === y2 && b.day - a.day > 2) {
    const v = Math.max(a.y + a.h, b.y + b.h) + 14
    return `M${x1 - 14} ${a.y + a.h}V${v - 6}q0 6 6 6H${b.x + 10}q6 0 6 -6V${b.y + b.h + 5}`
  }
  if (x2 >= x1 + 10) {
    const t = Math.min(46, (x2 - x1) / 2 + 8)
    return `M${x1} ${y1}C${x1 + t} ${y1} ${x2 - t} ${y2} ${x2} ${y2}`
  }
  // The dependent starts below or above its blocker.
  if (x2 >= a.x + 16) {
    const x = a.x + 12
    return `M${x} ${y2 > y1 ? a.y + a.h : a.y}C${x} ${y2} ${x} ${y2} ${x2} ${y2}`
  }
  const left = Math.min(a.x, x2) - 14
  return `M${a.x} ${y1}C${left} ${y1} ${left} ${y2} ${x2} ${y2}`
}

type Placed = { key: string; day: number; row: number; outside: boolean }

// The nodes of an open lane below y, and the y after them.
function laneNodes(model: PlanModel, lane: string, rows: number, places: Placed[], y: number) {
  const tall = new Set(places.filter((p) => model.critical(p.key)).map((p) => p.row))
  const top: number[] = []
  let end = y
  for (let row = 0; row < rows; row++) {
    top.push(end)
    end += tall.has(row) ? TALL_ROW : ROW
  }
  const nodes = places.map((p): MapNode => {
    const critical = model.critical(p.key)
    return {
      key: p.key,
      x: PAD + p.day * DAY,
      y: (top[p.row] ?? 0) + (tall.has(p.row) && !critical ? 19 : 0),
      w: critical ? WIDTH.critical : p.outside ? WIDTH.outside : WIDTH.small,
      h: critical ? HEIGHT.critical : HEIGHT.small,
      day: p.day,
      lane,
      critical,
      outside: p.outside,
    }
  })
  return { nodes, end: end + LANE_GAP }
}

// A closed lane shows one tick for each item.
function laneTicks(model: PlanModel, places: Placed[], y: number): MapTick[] {
  const perDay = new Map<number, number>()
  return places.map((p) => {
    const n = perDay.get(p.day) ?? 0
    perDay.set(p.day, n + 1)
    return { key: p.key, x: PAD + p.day * DAY + n * 14, y, runs: model.glyph(p.key) === 'runs' }
  })
}

// The links between the nodes that show. The critical lines are last, so they draw on top.
function mapLines(model: PlanModel, nodes: MapNode[]): MapLine[] {
  const byKey = new Map(nodes.map((n) => [n.key, n]))
  const lines: MapLine[] = []
  const line = (from: string, to: string, outside = false) => {
    const a = byKey.get(from)
    const b = byKey.get(to)
    if (!a || !b) return
    const [i, j] = [model.items.get(from), model.items.get(to)]
    const critical =
      a.critical && b.critical && !!i && !!j && slotOf(model.plan, i).end === slotOf(model.plan, j).start
    const kind = outside ? 'outside' : critical ? 'critical' : i?.epic === j?.epic ? 'within' : 'cross'
    lines.push({ from, to: [to], d: path(a, b, critical), kind, arrow: true })
  }
  for (const e of model.plan.edges) line(e.from, e.to)
  for (const i of model.plan.items) {
    for (const x of i.external) line(x, i.key, true)
    for (const d of i.dependents.filter(model.isOutside)) line(i.key, d, true)
  }
  return lines.sort((a, b) => Number(a.kind === 'critical') - Number(b.kind === 'critical'))
}

export function drawMap(model: PlanModel, l: Layout, closed: ReadonlySet<string>): MapDrawing {
  const nodes: MapNode[] = []
  const lanes: MapLane[] = []
  const ticks: MapTick[] = []
  let y = 6
  for (const lane of l.lanes) {
    const open = !closed.has(lane.id)
    const other = lane.id === 'other'
    lanes.push({
      id: lane.id,
      name: laneName(model, lane.id),
      count: count(lane.keys.length, other ? 'link' : 'open item'),
      note: other ? '' : laneNote(model, lane.keys),
      y,
      open,
    })
    y += LANE_HEAD
    const places = lane.keys.map((key) => ({
      key,
      ...(l.places.get(key) ?? { day: 0, row: 0, outside: false }),
    }))
    if (open) {
      const drawn = laneNodes(model, lane.id, lane.rows, places, y)
      nodes.push(...drawn.nodes)
      y = drawn.end
    } else {
      ticks.push(...laneTicks(model, places, y))
      y += TICKS
    }
  }
  nodes.sort((a, b) => a.day - b.day || a.y - b.y)
  const days = Math.max(l.days, ...nodes.map((n) => n.day + 2))
  const lines = mapLines(model, nodes)
  return { nodes, lanes, lines, ticks, days, width: PAD + days * DAY + PAD, height: Math.max(60, y) }
}

// The words of the two sides of the links of an item.
export const linkWords = (done: boolean): { up: string; down: string } =>
  done ? { up: 'Waited for', down: 'Unblocked' } : { up: 'Waits for', down: 'Unblocks' }

// The first keys of a list.
export const names = (keys: string[]): string =>
  keys.length > 3 ? `${keys.slice(0, 3).join(', ')} and ${keys.length - 3} more` : keys.join(', ')

// The lines of the tooltip of a node that need no read.
export function tipFacts(model: PlanModel, key: string): [string, string][] {
  const i = model.items.get(key)
  const slack = i && !i.critical && i.slack ? `, ${count(i.slack, 'day')} of slack` : ''
  const span = i?.state === 'done' ? '' : model.span(key)
  const words = linkWords(i?.state === 'done')
  const facts: [string, string][] = [
    ['Forecast', span && span + slack],
    [words.up, names(model.blockers(key))],
    [words.down, names(model.dependents(key))],
    ['Epic', model.plan.epics.find((e) => e.id === i?.epic)?.name ?? ''],
  ]
  return facts.filter(([, value]) => value)
}

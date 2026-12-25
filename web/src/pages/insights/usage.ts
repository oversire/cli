import type { TokenCounts, TokenUsageGroup, TokenUsagePage, UsageCost } from '../../api/wire/token-usage'
import { type Delta, delta, share, tokens, usd } from './format'

// The pure part of the Usage tab: pages of /v1/usage become tiles, a stacked day series, cards and the top table.

export type Segment = 'model' | 'phase' | 'project' | 'account'
export type Measure = 'tokens' | 'cost'

const DAY = 86_400_000

// The date of a time in a zone: "2026-12-24".
export const dayKey = (at: Date, tz: string) =>
  new Intl.DateTimeFormat('en-CA', {
    timeZone: tz,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).format(at)

export const addDays = (key: string, n: number) =>
  new Date(Date.parse(key) + n * DAY).toISOString().slice(0, 10)

// The dates of a period of `days` that ends today. The route takes a date as the whole day in the zone.
export function period(days: number, today: string) {
  const since = addDays(today, 1 - days)
  return {
    since,
    until: today,
    keys: Array.from({ length: days }, (_, n) => addDays(since, n)),
    // The 7 days before. The 30 day view takes its 7 day tiles from the day series.
    ...(days === 7 ? { before: { since: addDays(since, -7), until: addDays(since, -1) } } : {}),
  }
}

export type Cost = {
  kind: 'absent' | 'priced' | 'provisional' | 'partly' | 'notPriced'
  usd: number
}

const NO_COST: Cost = { kind: 'absent', usd: 0 }

export function costOf(cost: UsageCost | undefined, count: number): Cost {
  if (!cost) return NO_COST
  if (cost.unpricedTokens > 0)
    return cost.unpricedTokens >= count ? { kind: 'notPriced', usd: 0 } : { kind: 'partly', usd: cost.usd }
  return { kind: cost.provisional ? 'provisional' : 'priced', usd: cost.usd }
}

export function addCost(a: Cost, b: Cost): Cost {
  if (a.kind === 'absent') return b
  if (b.kind === 'absent') return a
  if (a.kind === 'notPriced' && b.kind === 'notPriced') return a
  const either = (...kinds: Cost['kind'][]) => kinds.includes(a.kind) || kinds.includes(b.kind)
  const kind = either('notPriced', 'partly') ? 'partly' : either('provisional') ? 'provisional' : 'priced'
  return { kind, usd: a.usd + b.usd }
}

export function costText(c: Cost): string {
  if (c.kind === 'absent') return '—'
  if (c.kind === 'notPriced') return 'not priced'
  return c.kind === 'provisional' ? `≈ ${usd(c.usd)}` : usd(c.usd)
}

export const total = (t: TokenCounts) => t.input + t.output + t.cacheRead + t.cacheWrite5m + t.cacheWrite1h

// "claude-opus-5-5" → "Opus 5.5". Another id stays.
export function modelName(id: string): string {
  const m = /^claude-([a-z])([a-z]*)-(\d+)-(\d+)$/.exec(id)
  return m ? `${m[1]?.toUpperCase()}${m[2]} ${m[3]}.${m[4]}` : id
}

type Cell = { tokens: number; cost: Cost }
const none: Cell = { tokens: 0, cost: NO_COST }
const add = (a: Cell, b: Cell): Cell => ({ tokens: a.tokens + b.tokens, cost: addCost(a.cost, b.cost) })
const cellOf = (g: TokenUsageGroup): Cell => ({
  tokens: total(g.tokens),
  cost: costOf(g.cost, total(g.tokens)),
})
const sum = (cells: Cell[]) => cells.reduce(add, none)

export type Series = { name: string; color: string; pattern: number }

const OKABE = ['#0072B2', '#D55E00', '#CC79A7', '#009E73', '#E69F00']
const GRAY = '#8D929C'
const PHASES: Record<string, Series> = {
  plan: { name: 'Plan', color: '#56B4E9', pattern: 0 },
  specCheck: { name: 'Spec check', color: '#E69F00', pattern: 2 },
  work: { name: 'Work', color: '#009E73', pattern: 3 },
  review: { name: 'Review', color: '#CC79A7', pattern: 4 },
  orchestration: { name: 'Orchestration', color: GRAY, pattern: 1 },
  other: { name: 'Other', color: GRAY, pattern: 5 },
}
const phaseOf = (raw: string) => (raw in PHASES ? raw : 'other')

const UNKNOWN = 'unknown'

export type Pages = {
  day: TokenUsagePage
  project: TokenUsagePage
  phase: TokenUsagePage
  account: TokenUsagePage
  item: TokenUsagePage
  epicItem: TokenUsagePage
  epic: TokenUsagePage
  scope: TokenUsagePage
  before?: TokenUsagePage
}

export type Names = {
  project(key: string): string
  account(id: string): string
  item(key: string): string
}

export type Tile = { label: string; value: string; delta?: Delta | undefined }
export type Bar = Cell & { key: string; name: string; dim?: boolean }
export type TopRow = Cell & {
  key: string
  title: string
  kind: string
  epic: boolean
  agents?: number | undefined
  epicWork?: string
}

const byValue =
  (measure: Measure) =>
  (a: Cell, b: Cell): number =>
    measure === 'cost' ? b.cost.usd - a.cost.usd : b.tokens - a.tokens

// The sums of the groups by one dimension.
function groupBy(page: TokenUsagePage, key: (g: TokenUsageGroup) => string): Map<string, Cell> {
  const out = new Map<string, Cell>()
  for (const g of page.groups) out.set(key(g), add(out.get(key(g)) ?? none, cellOf(g)))
  return out
}

const ranked = (cells: Map<string, Cell>, measure: Measure) =>
  [...cells].sort((a, b) => byValue(measure)(a[1], b[1]) || a[0].localeCompare(b[0]))

export const amount = (c: Cell, measure: Measure) => (measure === 'cost' ? c.cost.usd : c.tokens)

// The series of the day chart: the fixed phases, else the 5 largest values and "Other".
function stack(keys: string[], page: TokenUsagePage, segment: Segment, measure: Measure, names: Names) {
  const id = (g: TokenUsageGroup) =>
    segment === 'phase' ? phaseOf(g.key.phase ?? '') : (g.key[segment] ?? '')
  const inPeriod = { ...page, groups: page.groups.filter((g) => keys.includes(g.key.day ?? '')) }
  const totals = groupBy(inPeriod, id)
  const cells = groupBy(inPeriod, (g) => `${g.key.day}\n${id(g)}`)
  const present = [...totals.keys()].filter((k) => totals.get(k)?.tokens)

  let picked: (Series & { keys: string[] })[]
  if (segment === 'phase') {
    picked = Object.entries(PHASES).flatMap(([k, s]) => (present.includes(k) ? [{ ...s, keys: [k] }] : []))
  } else {
    const name = segment === 'model' ? modelName : segment === 'project' ? names.project : names.account
    const named = ranked(totals, measure)
      .map(([k]) => k)
      .filter((k) => present.includes(k) && k && !(segment === 'account' && k === UNKNOWN))
    picked = named
      .slice(0, 5)
      .map((k, n) => ({ name: name(k), color: OKABE[n] ?? GRAY, pattern: n, keys: [k] }))
    const shown = new Set(named.slice(0, 5))
    const rest = present.filter((k) => !shown.has(k))
    if (rest.length) {
      // Accounts with no id keep their own name.
      const nameless = segment === 'account' && rest.every((k) => !k || k === UNKNOWN)
      picked.push({ name: nameless ? 'Unknown account' : 'Other', color: GRAY, pattern: 5, keys: rest })
    }
  }
  const days = keys.map((day) => ({
    key: day,
    parts: picked.map((s) => sum(s.keys.map((k) => cells.get(`${day}\n${k}`) ?? none))),
  }))
  return {
    series: picked.map(({ name, color, pattern }) => ({ name, color, pattern })),
    days: days.map((d) => ({ key: d.key, parts: d.parts.map((c) => amount(c, measure)) })),
    cells: days.map((d) => sum(d.parts)),
  }
}

function tiles(days: number, pages: Pages, stacked: Cell[], measure: Measure, hasCost: boolean): Tile[] {
  const all = pages.day.total.tokens
  const count = total(all)
  const cost = costOf(pages.day.total.cost, count)
  const before = pages.before ? total(pages.before.total.tokens) : 0
  const change = (now: number, was: number, format: (x: number) => string) =>
    was > 0 ? delta(now, was, { upIsBad: true, format }) : undefined
  const count_ = (x: number) => tokens(Math.round(x))
  const out: Tile[] = [
    { label: `tokens, ${days} days`, value: tokens(count), delta: change(count, before, count_) },
  ]
  if (hasCost) {
    const was = pages.before ? costOf(pages.before.total.cost, before) : NO_COST
    const known = cost.kind !== 'notPriced' && cost.kind !== 'absent'
    out.push({
      label: cost.kind === 'partly' ? 'est. cost · part not priced' : `est. cost, ${days} days`,
      value: costText(cost),
      delta: known ? change(cost.usd, was.usd, usd) : undefined,
    })
  }
  if (days > 7 && stacked.length >= 14) {
    const week = (from: number, to?: number) => amount(sum(stacked.slice(from, to)), measure)
    const now = week(-7)
    const format = measure === 'cost' ? usd : count_
    out.push({
      label: measure === 'cost' ? 'est. cost, last 7 days' : 'last 7 days',
      value: format(now),
      delta: change(now, week(-14, -7), format),
    })
  }
  const part = (n: number, of: number) => (of ? share(n / of) : '—')
  const scope = pages.scope.groups
  out.push(
    { label: 'of tokens are cache reads', value: part(all.cacheRead, count) },
    {
      label: 'in subagents',
      value: part(
        sum(scope.filter((g) => g.key.scope === 'subagent').map(cellOf)).tokens,
        sum(scope.map(cellOf)).tokens,
      ),
    },
  )
  return out
}

function projectBars(page: TokenUsagePage, measure: Measure, names: Names): Bar[] {
  const rows = ranked(
    groupBy(page, (g) => g.key.project ?? ''),
    measure,
  )
  const named = rows.filter(([k]) => k)
  const out: Bar[] = named.slice(0, 5).map(([k, c]) => ({ ...c, key: k, name: names.project(k) }))
  const [first, ...more] = named.slice(5)
  if (first)
    out.push({
      ...sum(named.slice(5).map(([, c]) => c)),
      key: 'more',
      name: `${names.project(first[0])}${more.length ? ` · ${more.length} more` : ''}`,
    })
  const other = rows.find(([k]) => !k)
  if (other) out.push({ ...other[1], key: 'other', name: 'Other', dim: true })
  return out
}

// The 5 largest epics, then the 5 largest items outside them, by size.
function topRows(pages: Pages, measure: Measure, names: Names): TopRow[] {
  const epics = new Map<string, { cell: Cell; own: number; items: Set<string> }>()
  const inEpic = new Set<string>()
  for (const g of pages.epicItem.groups) {
    const { epic, item = '' } = g.key
    if (!epic) continue
    const e = epics.get(epic) ?? { cell: none, own: 0, items: new Set<string>() }
    e.cell = add(e.cell, cellOf(g))
    if (item === epic) e.own += total(g.tokens)
    else if (item) {
      e.items.add(item)
      inEpic.add(item)
    }
    epics.set(epic, e)
  }
  const agents = new Map(pages.epic.groups.map((g) => [g.key.epic, g.agents]))
  const largest = (rows: TopRow[]) =>
    rows.sort((a, b) => byValue(measure)(a, b) || a.key.localeCompare(b.key))
  const epicRows: TopRow[] = [...epics].map(([key, e]) => ({
    ...e.cell,
    key,
    title: names.item(key),
    kind: `Epic · ${e.items.size} item${e.items.size === 1 ? '' : 's'}`,
    epic: true,
    agents: agents.get(key),
    epicWork: e.cell.tokens ? share(e.own / e.cell.tokens) : '—',
  }))
  const itemRows: TopRow[] = pages.item.groups.flatMap((g) => {
    const key = g.key.item ?? ''
    if (!key || epics.has(key) || inEpic.has(key)) return []
    return [{ ...cellOf(g), key, title: names.item(key), kind: 'Item', epic: false, agents: g.agents }]
  })
  return largest([...largest(epicRows).slice(0, 5), ...largest(itemRows).slice(0, 5)])
}

export function figures(
  o: { days: number; keys: string[]; segment: Segment; measure: Measure },
  pages: Pages,
  names: Names,
) {
  const hasCost = Object.values(pages).some(
    (p: TokenUsagePage) => p.total.cost || p.groups.some((g) => g.cost),
  )
  const measure: Measure = hasCost ? o.measure : 'tokens'
  const chart = stack(o.keys, pages.day, o.segment, measure, names)
  const phases = groupBy(pages.phase, (g) => phaseOf(g.key.phase ?? ''))
  const accounts = groupBy(pages.account, (g) => g.key.account || UNKNOWN)
  return {
    hasCost,
    measure,
    tiles: tiles(o.days, pages, chart.cells, measure, hasCost),
    series: chart.series,
    days: chart.days,
    projects: projectBars(pages.project, measure, names),
    phases: Object.entries(PHASES).map(
      ([key, s]): Bar => ({ ...(phases.get(key) ?? none), key, name: s.name }),
    ),
    accounts: ranked(accounts, measure).map(
      ([key, c]): Bar => ({
        ...c,
        key,
        name: key === UNKNOWN ? 'Unknown account' : names.account(key),
        dim: key === UNKNOWN,
      }),
    ),
    top: topRows(pages, measure, names),
  }
}

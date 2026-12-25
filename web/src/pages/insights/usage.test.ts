import { describe, expect, it } from 'vitest'
import type { TokenUsagePage, UsageCost } from '../../api/wire/token-usage'
import { costText, dayKey, figures, type Pages, period } from './usage'

const counts = (n: number) => ({
  input: n,
  output: 0,
  cacheRead: 0,
  cacheWrite5m: 0,
  cacheWrite1h: 0,
  reasoning: 0,
})

const cost = (usd: number, unpricedTokens = 0): UsageCost => ({
  usd,
  listUsd: usd,
  provisional: false,
  unpricedTokens,
})

type Group = { key: Record<string, string>; n: number; cost?: UsageCost }

function page(groups: Group[] = [], all?: { n: number; cost?: UsageCost }): TokenUsagePage {
  return {
    by: [],
    more: false,
    since: '',
    until: '',
    tz: 'UTC',
    total: {
      messages: 0,
      tokens: counts(all?.n ?? groups.reduce((a, g) => a + g.n, 0)),
      ...(all?.cost ? { cost: all.cost } : {}),
    },
    groups: groups.map((g) => ({
      key: g.key,
      tokens: counts(g.n),
      messages: 1,
      models: [],
      first: '',
      last: '',
      ...(g.cost ? { cost: g.cost } : {}),
    })),
  }
}

const pages = (p: Partial<Pages>): Pages => ({
  day: page(),
  project: page(),
  phase: page(),
  account: page(),
  item: page(),
  epicItem: page(),
  epic: page(),
  scope: page(),
  ...p,
})

const names = { project: (k: string) => k, account: (k: string) => k, item: (k: string) => k }

const at = (days: number) => period(days, '2026-12-24')

const run = (days: number, p: Partial<Pages>, segment: 'model' | 'account' | 'phase' = 'model') =>
  figures({ days, keys: at(days).keys, segment, measure: 'tokens' }, pages(p), names)

it.each([
  ['Europe/Berlin', '2026-12-25'],
  ['America/New_York', '2026-12-24'],
])('the day of %s', (tz, day) => {
  expect(dayKey(new Date('2026-12-24T23:30:00Z'), tz)).toBe(day)
})

it('gives the dates of a period and the 7 days before', () => {
  expect(at(7)).toMatchObject({
    since: '2026-12-18',
    until: '2026-12-24',
    before: { since: '2026-12-11', until: '2026-12-17' },
  })
  expect(at(30).since).toBe('2026-11-25')
  expect(at(30).before).toBeUndefined()
  expect(at(30).keys).toHaveLength(30)
})

describe('series', () => {
  const day = (key: Record<string, string>, n: number): Group => ({
    key: { day: '2026-12-24', ...key },
    n,
  })

  it.each([
    [
      'the 5 largest models and the rest',
      'model' as const,
      ['claude-opus-5-5', 'b', 'c', 'd', 'e', 'f', 'g'].map((m, i) => day({ model: m }, 700 - i * 100)),
      ['Opus 5.5', 'b', 'c', 'd', 'e', 'Other'],
      [700, 600, 500, 400, 300, 300],
    ],
    [
      'accounts with no id',
      'account' as const,
      [day({ account: 'claude:a' }, 2), day({ account: 'unknown' }, 9)],
      ['claude:a', 'Unknown account'],
      [2, 9],
    ],
    [
      'the phases in their fixed order, a new phase as Other',
      'phase' as const,
      [day({ phase: 'review' }, 1), day({ phase: 'plan' }, 2), day({ phase: 'dream' }, 4)],
      ['Plan', 'Review', 'Other'],
      [2, 1, 4],
    ],
  ])('%s', (_, segment, groups, series, parts) => {
    const got = run(7, { day: page(groups) }, segment)
    expect(got.series.map((s) => s.name)).toEqual(series)
    expect(got.days.at(-1)?.parts).toEqual(parts)
    expect(new Set(got.series.map((s) => s.pattern)).size).toBe(series.length)
  })
})

describe('tiles', () => {
  const texts = (f: ReturnType<typeof run>) => f.tiles.map((t) => [t.label, t.value, t.delta?.text])

  it('compares 7 days with the 7 days before', () => {
    const got = run(7, {
      day: page([], { n: 1500, cost: cost(12) }),
      before: page([], { n: 1000, cost: cost(10) }),
    })
    expect(texts(got).slice(0, 2)).toEqual([
      ['tokens, 7 days', '2K', '▲ 50% · was 1K'],
      ['est. cost, 7 days', '$12', '▲ 20% · was $10'],
    ])
  })

  it('takes the last 7 of 30 days from the day series', () => {
    const groups = at(30).keys.map((day, n) => ({ key: { day, model: 'm' }, n: n < 23 ? 100 : 200 }))
    const got = run(30, { day: page(groups) })
    expect(texts(got)[1]).toEqual(['last 7 days', '1K', '▲ 100% · was 700'])
  })

  it.each([
    ['all tokens with a price', cost(3), 'est. cost, 7 days', '$3'],
    ['some with no price', cost(3, 10), 'est. cost · part not priced', '$3'],
    ['none with a price', cost(0, 100), 'est. cost, 7 days', 'not priced'],
  ])('shows the cost of %s', (_, c, label, value) => {
    const got = run(7, { day: page([], { n: 100, cost: c }) })
    expect(texts(got)[1]).toEqual([label, value, undefined])
  })
})

it('gives the epics with their own work, and the items outside them', () => {
  const got = run(7, {
    epicItem: page([
      { key: { epic: 'A-1', item: 'A-1' }, n: 10 },
      { key: { epic: 'A-1', item: 'A-2' }, n: 30 },
    ]),
    item: page([
      { key: { item: 'A-2' }, n: 30 },
      { key: { item: 'B-1' }, n: 90 },
    ]),
  })
  expect(got.top.map((r) => [r.key, r.kind, r.tokens, r.epicWork, costText(r.cost)])).toEqual([
    ['B-1', 'Item', 90, undefined, '—'],
    ['A-1', 'Epic · 1 item', 40, '25%', '—'],
  ])
})

import { describe, expect, it } from 'vitest'
import type { Event } from '../../api/wire/event'
import type { ReviewSummary } from '../../api/wire/review'
import { burnup, changes, count, duration, endText, money, stepLine } from './model'

const row = (at: string, kind: string, item: string, group?: string): Event => ({
  seq: 1,
  id: at,
  at,
  seenAt: at,
  via: 'test',
  kind,
  item,
  parentItem: 'epic:E',
  actor: 'a',
  actorType: 'human',
  summary: '',
  ...(group && { payload: { group } }),
})

describe('endText', () => {
  it.each([
    [{ state: 'done', forecast: { start: '2026-01-01' } }, 'Done.'],
    [{ state: 'active', forecast: { start: '2026-01-01' } }, 'No end date.'],
    [{ state: 'active', forecast: { start: '2026-01-01' }, targetDate: '2026-02-03' }, 'Due 3 Feb.'],
    [{ state: 'active', forecast: { start: '2026-01-01', end: '2026-02-03' } }, 'Ends about 3 Feb.'],
    [
      { state: 'active', forecast: { start: '2026-01-01', end: '2026-02-03', lateBy: 2 } },
      'Ends about 3 Feb, 2 days late.',
    ],
  ])('%o', (view, text) => {
    expect(endText(view)).toBe(text)
  })
})

describe('burnup', () => {
  it('counts the scope and the done members, and ends at the rollup', () => {
    const rows = [
      row('2026-01-01T10:00:00Z', 'epic.item_added', 'A-1'),
      row('2026-01-01T11:00:00Z', 'epic.item_added', 'A-2'),
      row('2026-01-01T12:00:00Z', 'item.state_changed', 'A-1', 'completed'),
      row('2026-01-01T13:00:00Z', 'item.state_changed', 'A-9', 'completed'),
      row('2026-01-01T14:00:00Z', 'epic.item_removed', 'A-2'),
    ]
    const now = Date.parse('2026-01-02T00:00:00Z')
    const points = burnup(rows, 'epic:E', { total: 3, done: 1, ended: false, now })
    expect(points.map((p) => [p.scope, p.done])).toEqual([
      [0, 0],
      [1, 0],
      [2, 0],
      [2, 1],
      [1, 1],
      [3, 1],
    ])
    expect(points[points.length - 1]?.at).toBe(now)
  })

  it('draws a step line', () => {
    const points = [
      { at: 0, scope: 0, done: 0 },
      { at: 10, scope: 2, done: 1 },
    ]
    expect(stepLine(points, 'scope', 100, 10)).toBe('0,10 0,10 100,10 100,0')
  })
})

describe('changes', () => {
  const members = [
    { key: 'A-1', title: 'one' },
    { key: 'A-2', title: 'two' },
    { key: 'A-3', title: 'three' },
  ]
  const review = (key: string, stale: boolean): ReviewSummary => ({
    key,
    kind: 'code',
    machine: 'm',
    state: 'ready',
    pending: 0,
    root: '',
    round: 1,
    unanswered: 0,
    repos: [],
    subitems: [],
    updatedAt: '2026-01-01T00:00:00Z',
    approval: { at: '2026-01-01T00:00:00Z', heads: [], round: 1, stale },
  })
  const pull = {
    repo: 'o/r',
    number: 4,
    title: 't',
    state: 'merged',
    url: 'u',
    head: 'h',
    base: 'main',
    draft: false,
    author: 'a',
    mine: true,
    updatedAt: '2026-01-01T00:00:00Z',
    item: 'A-3',
  }

  it.each([
    [false, ['A-2', 'A-3']],
    [true, ['A-1', 'A-2', 'A-3']],
  ])('showApproved %s', (show, keys) => {
    const got = changes(members, [review('A-1', false), review('A-2', true)], [pull], show)
    expect(got.map((c) => c.key)).toEqual(keys)
    expect(got[got.length - 1]?.merged).toBe(true)
  })
})

it.each([
  [duration(400), '< 1 s'],
  [duration(41_000), '41 s'],
  [duration(480_000), '8 min'],
  [duration(10_800_000), '3 h'],
  [duration(530_220_000), '147 h 17 min'],
  [count(842), '842'],
  [count(6_000), '6K'],
  [count(2_300_000), '2.3M'],
  [count(574_000_000), '574M'],
  [count(3_400_000_000), '3.40B'],
  [money(918.4), '$918'],
  [money(1.234), '$1.23'],
  [money(0.021), '2¢'],
  [money(0), '$0'],
])('writes a number as %#: %s', (text, want) => {
  expect(text).toBe(want)
})

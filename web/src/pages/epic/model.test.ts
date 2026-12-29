import { describe, expect, it } from 'vitest'
import type { PullRow } from '../../api/wire/ci'
import type { Event } from '../../api/wire/event'
import type { ReviewSummary } from '../../api/wire/review'
import type { ItemRow } from '../../api/wire/work'
import { burnup, changeRow, changes, count, duration, endText, memberRow, money, stepLine } from './model'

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

const review = (key: string, patch: Partial<ReviewSummary> = {}): ReviewSummary => ({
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
  ...patch,
})

const approval = (stale: boolean) => ({ at: '2026-01-01T00:00:00Z', heads: [], round: 1, stale })

const pull: PullRow = {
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
  additions: 7,
  deletions: 2,
  item: 'A-3',
}

describe('changes', () => {
  const members = ['A-1', 'A-2', 'A-3', 'A-4'].map((key) => ({ key, title: key }))
  const reviews = [
    review('A-1', { approval: approval(false) }),
    review('A-2', { approval: approval(true) }),
    review('A-4', { state: 'merged', approval: approval(false) }),
  ]

  it.each([
    [false, ['A-2', 'A-3', 'A-4']],
    [true, ['A-1', 'A-2', 'A-3', 'A-4']],
  ])('showApproved %s', (show, keys) => {
    expect(changes(members, reviews, [pull], show).map((c) => c.key)).toEqual(keys)
  })
})

describe('changeRow', () => {
  const repo = (name: string, added: number, removed: number) => ({
    name,
    added,
    removed,
    ahead: 3,
    base: 'main',
    behind: 0,
    branch: 'b',
    dirty: false,
    files: 1,
    merge: 'fastForward' as const,
  })
  const landed = (name: string, commits: number) => ({
    name,
    commits,
    base: 'main',
    path: '',
    pushed: true,
    source: 'merge' as const,
    to: 'a',
  })
  const merged = review('A-1', {
    state: 'merged',
    mergedAt: '2026-01-02T00:00:00Z',
    repos: [repo('cli', 10, 1), repo('cloud', 5, 0)],
    landed: [landed('cli', 2), landed('cloud', 4)],
  })

  it.each([
    ['a merged review', merged, [], ['merged', ['cli', 'cloud'], 6, 15, 1, '2026-01-02T00:00:00Z']],
    [
      'a ready review',
      review('A-1', { repos: [repo('cli', 1, 1)] }),
      [],
      ['ready', ['cli'], 3, 1, 1, undefined],
    ],
    ['only a pull request', undefined, [pull], ['merged', ['r'], undefined, 7, 2, undefined]],
  ])('%s', (_, r, pulls, want) => {
    const [c] = changes([{ key: pulls.length ? 'A-3' : 'A-1', title: '' }], r ? [r] : [], pulls, true)
    const row = changeRow(c as NonNullable<typeof c>)
    expect([row.state, row.repos, row.commits, row.added, row.removed, row.mergedAt]).toEqual(want)
  })
})

describe('memberRow', () => {
  const item = (status: string, group: string): ItemRow => ({
    key: 'A-1',
    title: '',
    project: 'A',
    group,
    status,
    assignees: [],
    labels: [],
    updatedAt: '',
    url: '',
    blockedBy: ['A-2'],
    blocks: ['A-3', 'B-1'],
  })

  it.each([
    ['a member with no item', undefined, 'working', 'progress', 0],
    ['an item', item('In Review', 'review'), 'ready', 'review', 3],
    ['Backlog', item('Backlog', 'todo'), 'ready', 'backlog', 3],
    ['Cancelled', item('Cancelled', 'done'), 'done', 'canceled', 3],
    ['Canceled', item('Canceled', 'done'), 'done', 'canceled', 3],
  ])('%s', (_, row, state, group, links) => {
    const got = memberRow({ key: 'A-1', title: '', state }, row)
    expect([got.group, got.links]).toEqual([group, links])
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

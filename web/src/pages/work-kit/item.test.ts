import { describe, expect, it } from 'vitest'
import type { ItemRow } from '../../api/wire/work'
import {
  age,
  duration,
  filterRows,
  type GroupOptions,
  groupWork,
  type Marks,
  rowNotes,
  rowState,
} from './item'

const now = new Date(2026, 11, 24, 12, 0)
const day = (ago: number) => new Date(2026, 11, 24 - ago, 9, 0).toISOString()

function row(key: string, group: string, more: Partial<ItemRow> = {}): ItemRow {
  const project = key.split('-')[0] ?? ''
  return {
    key,
    group,
    project,
    title: key,
    url: '',
    assignees: [],
    labels: [],
    updatedAt: day(0),
    ...more,
  }
}

const marks: Marks = {
  needs: new Set(['A-2']),
  urgent: new Set(['A-4']),
  working: new Set(['B-1']),
  queued: new Set(['A-5']),
  cleanup: new Set(['A-7']),
}

const rows = [
  row('A-1', 'todo', { favorite: true }),
  row('A-2', 'progress'),
  row('A-3', 'progress', { priority: 'Urgent' }),
  row('A-4', 'review', { priority: 'Low' }),
  row('B-1', 'blocked'),
  row('A-5', 'todo', { status: 'Todo' }),
  row('A-6', 'todo', { status: 'Backlog' }),
  row('A-7', 'done', { subDone: 1, subTotal: 3 }),
  row('A-8', 'done', { updatedAt: day(3) }),
  row('A-9', 'done', { updatedAt: day(9) }),
]

describe('the work list', () => {
  const o: GroupOptions = { by: 'state', marks, now, allDone: false }
  it.each([
    [
      'by state',
      o,
      'Favorites:A-1 Needs you:A-2 In progress:A-4,B-1,A-3 Ready:A-5 Backlog:A-6 Done today:A-7',
    ],
    [
      'with done of 7 days',
      { ...o, allDone: true },
      'Favorites:A-1 Needs you:A-2 In progress:A-4,B-1,A-3 Ready:A-5 Backlog:A-6 Done, last 7 days:A-7,A-8',
    ],
    ['by project', { ...o, by: 'project' as const }, 'A:A-2,A-3,A-4,A-1,A-5,A-6,A-7 B:B-1'],
  ])('groups and sorts %s', (_, options, want) => {
    const got = groupWork(rows, options).map((g) => `${g.title}:${g.rows.map((r) => r.key).join(',')}`)
    expect(got.join(' ')).toBe(want)
  })

  const labeled = [row('A-1', 'todo', { labels: ['Bug'] }), row('B-2', 'todo', { title: 'Fix the door' })]
  it.each([
    [{ text: ' bug ' }, 'A-1'],
    [{ text: 'DOOR' }, 'B-2'],
    [{ text: 'b-2' }, 'B-2'],
    [{ project: 'A' }, 'A-1'],
    [{}, 'A-1 B-2'],
  ])('filters with %o', (filter, want) => {
    expect(
      filterRows(labeled, filter)
        .map((r) => r.key)
        .join(' '),
    ).toBe(want)
  })

  it('marks a row', () => {
    const marked = rows.map((r) => [r.key, rowState(r, marks), rowNotes(r, marks).join('; ')].join(' '))
    expect(marked).toContain('A-2 you ')
    expect(marked).toContain('A-5 queue Queued')
    expect(marked).toContain('A-7 pass 1 of 3; Done, 2 open; Done, cleanup')
    expect([day(0), day(3), day(30)].map((at) => age(at, now))).toEqual(['3h', '3d', '4w'])
  })
})

it('formats a duration', () => {
  expect([duration(0), duration(4000), duration(125_000), duration(11_460_000)]).toEqual([
    '0 min',
    '4 s',
    '2 min',
    '3 h 11 min',
  ])
})

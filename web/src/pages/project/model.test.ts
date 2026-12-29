import { describe, expect, it } from 'vitest'
import type { ItemRow, ProjectRow } from '../../api/wire/work'
import {
  byFavorite,
  columns,
  groups,
  headLine,
  listRows,
  neighbor,
  onlyProject,
  openTab,
  words,
} from './model'

const item = (key: string, more: Partial<ItemRow> = {}): ItemRow => ({
  key,
  title: key,
  url: '',
  project: 'A',
  group: 'todo',
  assignees: [],
  labels: [],
  updatedAt: '2026-01-01T00:00:00Z',
  ...more,
})

const rows = [
  item('A-1', { statusId: 'todo', assignees: ['Me'], epic: 'e1', title: 'The first' }),
  item('A-2', { statusId: 'doing', parent: 'A-1' }),
  item('A-3', { statusId: 'done', group: 'done' }),
]
const states = [
  { id: 'todo', name: 'Todo' },
  { id: 'doing', name: 'Doing' },
  { id: 'done', name: 'Done' },
]
const facts = { me: 'Me', sessions: new Set(['A-1']), failing: new Set(['A-2']) }

it.each([
  [286, { end: '2027-01-13', critical: ['a', 'b'] }, '286 open items · Ends 13 Jan · 2 on the critical path'],
  [1, undefined, '1 open item'],
  [0, { end: '2027-01-13', critical: [] }, '0 open items'],
  [undefined, { end: '2027-01-13' }, ''],
])('gives the line of the head for %s open items', (open, plan, line) => {
  expect(headLine(open, plan)).toBe(line)
})

describe('listRows', () => {
  it.each([
    [null, ['A-1']],
    ['sub,done', ['A-1', 'A-2', 'A-3']],
    ['mine', ['A-1']],
    ['session', ['A-1']],
    ['ci', []],
    ['ci,sub', ['A-2']],
  ])('show=%s', (show, keys) => {
    expect(listRows(rows, words(show), facts).map((r) => r.key)).toEqual(keys)
  })

  it.each([
    ['the key', 'a-2', ['A-2']],
    ['the title', 'first', ['A-1']],
    ['the words in any order', 'first the', ['A-1']],
    ['a done item', 'a-3', ['A-3']],
    ['nothing', 'zzz', []],
  ])('filters by a text that matches %s', (_, text, keys) => {
    expect(listRows(rows, ['sub'], { ...facts, text }).map((r) => r.key)).toEqual(keys)
  })
})

it('groups by state and by epic', () => {
  expect(groups(rows.slice(0, 1), states).map((g) => g.title)).toEqual(['Todo'])
  expect(groups(rows, states, [{ id: 'e1', name: 'One' }]).map((g) => [g.title, g.rows.length])).toEqual([
    ['One', 1],
    ['No epic', 2],
  ])
})

it.each([
  ['list', 'q=x&by=epic', 'items?q=x&by=epic'],
  ['list', '', 'items'],
  ['board', '', undefined],
])('opens the old list address in Items: %s?%s', (tab, query, want) => {
  expect(openTab(tab, new URLSearchParams(query))).toBe(want)
})

describe('board moves', () => {
  it('has one column for each state', () => {
    expect(columns(states, rows.slice(0, 1)).map((c) => c.rows.length)).toEqual([1, 0, 0])
  })

  it.each([
    ['todo', 1, 'doing'],
    ['doing', -1, 'todo'],
    ['todo', -1, undefined],
    ['done', 1, undefined],
    ['gone', 1, undefined],
  ] as const)('%s %d', (from, step, to) => {
    expect(neighbor(states, from, step)?.id).toBe(to)
  })
})

it.each([
  ['work', 'work?project=A'],
  ['project/B', 'work/items?project=A'],
])('only this project from %s', (path, to) => {
  expect(onlyProject(path, 'A')).toBe(to)
})

it.each([
  ['no favorite', {}, ['ABC', 'Acme', 'zeta']],
  ['two favorites', { ZET: { favorite: true }, ACM: { favorite: true } }, ['Acme', 'zeta', 'ABC']],
  ['a hidden favorite', { ZET: { favorite: true, hidden: true } }, ['ABC', 'Acme']],
])('puts favorites first: %s', (_, looks, names) => {
  const projects = [
    { identifier: 'ZET', name: 'zeta' },
    { identifier: 'ACM', name: 'Acme' },
    { identifier: 'ABC', name: 'ABC' },
  ].map((p) => ({ ...p, url: '' }))
  const marked = Object.fromEntries(
    Object.entries(looks).map(([key, look]) => [key, { mark: 'letter' as const, ...look }]),
  )
  expect(byFavorite(projects as ProjectRow[], marked).map((p) => p.name)).toEqual(names)
})

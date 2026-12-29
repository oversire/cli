import { describe, expect, it } from 'vitest'
import {
  openView,
  optionsOf,
  savedView,
  type TableView,
  tableRows,
  type ViewSpec,
  viewQuery,
} from './tableView'

type Row = { key: string; title?: string; lines?: number; at?: string; state: string; parts: string[] }

const rows: Row[] = [
  { key: 'A-10', title: 'beta', lines: 5, at: '2026-12-02T00:00:00Z', state: 'done', parts: ['cli'] },
  { key: 'A-9', title: 'Alpha', lines: 40, state: 'todo', parts: ['cli', 'cloud'] },
  { key: 'A-100', title: '', at: '2026-12-01T00:00:00Z', state: 'done', parts: [] },
  { key: 'A-11', title: 'gamma', lines: 5, at: '2026-12-03T00:00:00Z', state: 'done', parts: ['cloud'] },
]

const spec: ViewSpec<Row> = {
  orders: [
    { id: 'key', label: 'Number', value: (r) => r.key },
    { id: 'title', label: 'Title', value: (r) => r.title },
    { id: 'lines', label: 'Lines', down: true, value: (r) => r.lines },
    { id: 'at', label: 'Date', down: true, value: (r) => (r.at ? Date.parse(r.at) : undefined) },
  ],
  first: { by: 'key', down: false },
  states: [
    ['todo', 'To do'],
    ['done', 'Done'],
    ['blocked', 'Blocked'],
  ],
  stateOf: (r) => r.state,
  partsOf: (r) => r.parts,
  words: (r) => [r.key, r.title ?? ''],
  tie: (a, b) => a.key.localeCompare(b.key, 'en', { numeric: true }),
}

const base: TableView = { q: '', part: '', state: '', sort: spec.first }
const keys = (patch: Partial<TableView>) => tableRows(rows, spec, { ...base, ...patch }).map((r) => r.key)

describe('tableRows', () => {
  it.each([
    ['key', false, ['A-9', 'A-10', 'A-11', 'A-100']],
    ['key', true, ['A-100', 'A-11', 'A-10', 'A-9']],
    ['title', false, ['A-9', 'A-10', 'A-11', 'A-100']],
    ['title', true, ['A-11', 'A-10', 'A-9', 'A-100']],
    ['lines', false, ['A-10', 'A-11', 'A-9', 'A-100']],
    ['lines', true, ['A-9', 'A-10', 'A-11', 'A-100']],
    ['at', false, ['A-100', 'A-10', 'A-11', 'A-9']],
    ['at', true, ['A-11', 'A-10', 'A-100', 'A-9']],
  ])('orders by %s, down %s', (by, down, want) => {
    expect(keys({ sort: { by, down } })).toEqual(want)
  })

  it.each<[Partial<TableView>, string[]]>([
    [{ q: 'ALP' }, ['A-9']],
    [{ state: 'done' }, ['A-10', 'A-11', 'A-100']],
    [{ part: 'cloud' }, ['A-9', 'A-11']],
    [{ q: 'a-1', state: 'done', part: 'cloud' }, ['A-11']],
  ])('filters by %j', (patch, want) => {
    expect(keys(patch)).toEqual(want)
  })
})

it('counts all rows for the options, and keeps the selected value', () => {
  const got = optionsOf(rows, spec, { ...base, q: 'none', state: 'blocked', part: 'web' })
  expect(got.states.map((o) => `${o.value} ${o.count}`)).toEqual(['todo 1', 'done 3', 'blocked 0'])
  expect(got.parts.map((o) => `${o.value} ${o.count}`)).toEqual(['cli 2', 'cloud 2', 'web 0'])
})

describe('openView', () => {
  const open = (query: string, saved: string, back = false, held?: { q: string; part: string }) =>
    openView(spec, { query: new URLSearchParams(query), saved, back, ...(held && { held }) })

  it.each([
    ['the URL wins', open('sort=-lines&state=todo', 'sort=title&state=done'), '', '', 'todo', '-lines'],
    ['then the preference', open('', 'sort=title&state=done'), '', '', 'done', 'title'],
    [
      'on Back the preference wins',
      open('sort=-lines&state=todo&q=x', 'sort=title', true),
      'x',
      '',
      '',
      'title',
    ],
    ['a held text comes back', open('', '', false, { q: 'x', part: 'cli' }), 'x', 'cli', '', 'key'],
    ['the URL wins over a held text', open('q=y', '', false, { q: 'x', part: '' }), 'y', '', '', 'key'],
    ['an unknown value gives the default', open('sort=size&state=odd', 'sort=-no'), '', '', '', 'key'],
  ])('%s', (_, view, q, part, state, sort) => {
    const got = `${view.sort.down ? '-' : ''}${view.sort.by}`
    expect([view.q, view.part, view.state, got]).toEqual([q, part, state, sort])
  })

  it.each<[TableView, string]>([
    [base, ''],
    [{ q: 'a b', part: 'cli', state: 'done', sort: { by: 'lines', down: true } }, 'sort=-lines&state=done'],
  ])('reads back the URL and the preference of %j', (view, saved) => {
    const query = Object.entries(viewQuery(spec, view)).filter((e): e is [string, string] => !!e[1])
    expect(savedView(spec, view)).toBe(saved)
    expect(open(new URLSearchParams(query).toString(), '')).toEqual(view)
    expect(open('', saved)).toEqual({ ...view, q: '', part: '' })
  })
})

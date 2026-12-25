import { expect, it } from 'vitest'
import type { EpicRow, NeedsRow } from '../../api/wire/work'
import { marksOf, shownEpics } from './model'

const epic = (id: string, o: Partial<EpicRow> = {}): EpicRow => ({
  id,
  shortId: id,
  title: id,
  project: 'CAR',
  state: 'active',
  done: 0,
  started: 0,
  total: 1,
  next: [],
  progress: '',
  eventKey: '',
  ...o,
})

const epics = [
  epic('open'),
  epic('soon', { targetDate: '2027-01-02', mine: true }),
  epic('late', { targetDate: '2026-12-01', lateDays: 23 }),
  epic('later', { targetDate: '2027-02-01', project: 'SLING' }),
  epic('closed', { state: 'done' }),
]

it.each([
  ['all open epics', {}, ['late', 'soon', 'later', 'open']],
  ['the epics of a project', { project: 'SLING' }, ['later']],
  ['my epics', { mine: true }, ['soon']],
  ['the done epics too', { done: true }, ['late', 'soon', 'later', 'closed', 'open']],
])('lists %s, late first', (_, filter, want) => {
  const got = shownEpics(epics, { project: '', mine: false, done: false, ...filter })
  expect(got.map((e) => e.id)).toEqual(want)
})

it('marks a stuck item as urgent, and a question as one that needs the user', () => {
  const row = (kind: string, key: string) => ({ kind, key }) as NeedsRow
  const marks = marksOf([row('question', 'A-1'), row('stuck', 'A-2'), row('done', 'A-3')], [], undefined, {})
  expect([[...marks.needs], [...marks.urgent]]).toEqual([['A-1'], ['A-2']])
})

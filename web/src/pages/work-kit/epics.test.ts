import { expect, it } from 'vitest'
import type { EpicRow } from '../../api/wire/work'
import { openAfterClose, shownEpics } from './epics'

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

it.each([
  ['done with open items', { state: 'done' }, true],
  ['done with all items done', { state: 'done', done: 1 }, false],
  ['canceled', { state: 'canceled' }, false],
  ['active', {}, false],
])('opens again an epic that is %s: %o', (_, facts, want) => {
  expect(openAfterClose(epic('e', facts))).toBe(want)
})

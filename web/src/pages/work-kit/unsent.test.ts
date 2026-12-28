import { describe, expect, it } from 'vitest'
import { refusedLine, unsentAt, unsentNews, waitingLine, waitingTitle } from './unsent'

describe('unsent changes', () => {
  const refused = { id: 'r1', at: '', text: 'priority to High', reason: 'A time entry is open.' }
  const unsent = { tracker: 'Big Timer', count: 3, fields: ['status', 'assignees'] }

  it.each([
    ['status', 'Big Timer'],
    ['assignees', 'Big Timer'],
    ['priority', undefined],
  ] as const)('marks the field %s', (field, tracker) => {
    expect(unsentAt(unsent, field)).toBe(tracker)
    expect(unsentAt(undefined, field)).toBeUndefined()
  })

  it.each([
    [1, '1 change is not in Big Timer yet'],
    [3, '3 changes are not in Big Timer yet'],
  ])('counts %i', (count, title) => {
    expect(waitingTitle({ ...unsent, count })).toBe(title)
  })

  const now = new Date(2027, 0, 12, 14, 3)
  const at = (minutes: number, seconds = 0) => new Date(2027, 0, 12, 14, minutes, seconds).toISOString()
  const time = new Date(at(2)).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })

  it.each([
    ['a try in a minute', { since: at(2), nextTry: at(4) }, `Since ${time}. Next try in 1 min.`],
    ['a try in seconds', { since: at(2), nextTry: at(3, 20) }, `Since ${time}. Next try in 20 s.`],
    ['the time is over', { since: at(2), nextTry: at(3) }, `Since ${time}. It tries now.`],
    ['no next try', { since: at(2) }, `Since ${time}.`],
    ['no time', {}, ''],
  ])('tells the time: %s', (_, times, line) => {
    expect(waitingLine({ ...unsent, ...times }, now)).toBe(line)
  })

  it('gives the date of an older change', () => {
    const since = new Date(2027, 0, 10, 9, 0).toISOString()
    expect(waitingLine({ ...unsent, since }, now)).toContain('10')
  })

  it.each([
    [undefined, 'Change: priority to High.'],
    ['The priority is Medium again.', 'Change: priority to High. The priority is Medium again.'],
  ])('tells the refused change', (after, line) => {
    expect(refusedLine({ ...refused, ...(after ? { now: after } : {}) })).toBe(line)
  })

  it.each([
    ['a box comes', undefined, unsent, '3 changes are not in Big Timer yet'],
    ['the count changes', unsent, { ...unsent, count: 1 }, '1 change is not in Big Timer yet'],
    ['only the time changes', unsent, { ...unsent, nextTry: at(9) }, undefined],
    [
      'a refusal comes',
      unsent,
      { ...unsent, count: 0, refused: [refused] },
      'Big Timer refused a change: priority to High',
    ],
    ['the boxes go', unsent, undefined, 'No change waits for Big Timer'],
    ['there is no box', undefined, undefined, undefined],
  ])('tells the live region: %s', (_, was, is, news) => {
    expect(unsentNews(was, is)).toBe(news)
  })
})

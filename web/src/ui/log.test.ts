import { describe, expect, it } from 'vitest'
import { visibleRange } from './layout'
import { filterLines, type LogFilter, type LogLine, markHits, type Reader, scrolled, unseen } from './log'

const lines: LogLine[] = [
  { id: '1', text: 'go test ./hooks', kind: 'cmd' },
  { id: '2', text: 'FAIL hooks', kind: 'err', unit: 'hooks' },
  { id: '3', text: 'ok events', kind: 'ok', unit: 'events' },
  { id: '4', text: 'FAIL events', kind: 'err', unit: 'events' },
]
const all: LogFilter = { errors: false, query: '' }

describe('log', () => {
  it.each<[string, Partial<LogFilter>, string[]]>([
    ['no filter', {}, ['1', '2', '3', '4']],
    ['errors only', { errors: true }, ['2', '4']],
    ['one unit', { unit: 'events' }, ['3', '4']],
    ['errors of one unit', { errors: true, unit: 'events' }, ['4']],
    ['a search, with any case', { query: 'fail' }, ['2', '4']],
    ['all three', { errors: true, unit: 'hooks', query: 'events' }, []],
  ])('shows the lines for %s', (_, filter, want) => {
    expect(filterLines(lines, { ...all, ...filter }).map((l) => l.id)).toEqual(want)
  })

  it('marks each hit of the search', () => {
    expect(markHits('Fail fail', 'FAIL')).toEqual([
      { text: 'Fail', hit: true },
      { text: ' ', hit: false },
      { text: 'fail', hit: true },
    ])
    expect(markHits('ok', '')).toEqual([{ text: 'ok', hit: false }])
  })

  // The box shows 100 px of 1000 px.
  const view = { height: 100, full: 1000 }
  it.each<[string, Reader, number, number, Reader]>([
    ['a scroll up stops Follow', { follow: true }, 500, 900, { follow: false, mark: '4' }],
    ['new lines alone do not stop it', { follow: true }, 900, 900, { follow: true }],
    ['a scroll down keeps it off', { follow: false, mark: '1' }, 600, 500, { follow: false, mark: '1' }],
    ['the end starts it again', { follow: false, mark: '1' }, 890, 500, { follow: true }],
  ])('%s', (_, reader, top, lastTop, want) => {
    expect(scrolled(reader, { ...view, top, lastTop }, '4')).toEqual(want)
  })

  it('counts the new lines of the filter after Follow stopped', () => {
    const count = (reader: Reader, filter: Partial<LogFilter> = {}) =>
      unseen(lines, filterLines(lines, { ...all, ...filter }), reader)
    expect(count({ follow: true })).toBe(0)
    expect(count({ follow: false, mark: '2' })).toBe(2)
    expect(count({ follow: false, mark: '2' }, { errors: true })).toBe(1)
    // The line of the mark left the log.
    expect(count({ follow: false, mark: '0' })).toBe(4)
  })

  it.each([
    [0, 0, 8],
    [1900, 98, 108],
    [94_900, 4992, 5000],
  ])('keeps only the lines near %i px in the page', (top, start, end) => {
    expect(visibleRange(top, 100, 19, 5000, 2)).toEqual({ start, end })
  })
})

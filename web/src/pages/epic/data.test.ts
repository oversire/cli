import { describe, expect, it } from 'vitest'
import type { get, Query } from '../../api/client'
import { eventLoader } from './data'

const row = (seq: number) => ({ seq })

describe('eventLoader', () => {
  it('reads each page, then only the new rows', async () => {
    const asked: (number | undefined)[] = []
    let pages = [
      { events: [row(1), row(2)], next: 2, more: true },
      { events: [row(5)], next: 5, more: false },
    ]
    const read = (async (_path: string, o: { query: Query }) => {
      asked.push(o.query.after as number | undefined)
      return pages.shift() ?? { events: [], next: o.query.after, more: false }
    }) as unknown as typeof get
    const load = eventLoader('EPIC-AB', 'epic.*', read)
    const signal = new AbortController().signal

    const first = await load(signal)
    expect(first.map((e) => e.seq)).toEqual([1, 2, 5])
    expect(await load(signal)).toBe(first)
    pages = [{ events: [row(8)], next: 8, more: false }]
    expect((await load(signal)).map((e) => e.seq)).toEqual([1, 2, 5, 8])
    expect(asked).toEqual([undefined, 2, 5, 5])
  })
})

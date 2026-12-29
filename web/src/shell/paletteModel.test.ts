import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { PaletteSearch } from './paletteModel'
import type { PaletteItem } from './registry'

const item = (title: string, key?: string): PaletteItem => ({
  id: title,
  title,
  to: title,
  ...(key && { key }),
})
const command = { id: 'cmd:1', title: 'Open trebi 7', group: 'Command', run: () => {} }

// A search that answers when the test says so.
function setup(listed: PaletteItem[] = []) {
  const calls: { query: string; signal: AbortSignal; answer(items: PaletteItem[] | Error): Promise<void> }[] =
    []
  const search = new PaletteSearch(
    [
      { group: 'Pull requests', items: async () => listed },
      {
        group: 'Tickets',
        find: (query, signal) =>
          new Promise((resolve, reject) => {
            const answer = async (items: PaletteItem[] | Error) => {
              if (items instanceof Error) reject(items)
              else resolve(items)
              await vi.advanceTimersByTimeAsync(0)
            }
            calls.push({ query, signal, answer })
          }),
      },
    ],
    () => {},
    () => {},
  )
  const ask = async (query: string) => {
    search.ask(query)
    await vi.advanceTimersByTimeAsync(120)
    return calls.at(-1) as (typeof calls)[number]
  }
  const view = () => {
    const v = search.view([[command]])
    return { ...v, rows: v.rows.map((r) => r.title) }
  }
  return { search, calls, ask, view }
}

describe('PaletteSearch', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => vi.useRealTimers())

  it('calls find 120 ms after the last key press', async () => {
    const { search, calls } = setup()
    search.ask('doo')
    await vi.advanceTimersByTimeAsync(119)
    search.ask('door')
    await vi.advanceTimersByTimeAsync(120)
    expect(calls.map((c) => c.query)).toEqual(['door'])
  })

  it('does not take an old answer after a new one', async () => {
    const { ask, view } = setup()
    const old = await ask('door')
    const next = await ask('doors')
    expect(old.signal.aborted).toBe(true)
    await next.answer([item('The new doors')])
    await old.answer([item('The old door')])
    expect(view()).toEqual({ rows: ['The new doors'], busy: false, moving: false, failed: [] })
  })

  it('keeps the rows that still match while it looks again, and keeps the order of find', async () => {
    const { ask, view } = setup()
    const first = await ask('door')
    await first.answer([item('A door'), item('Body match only')])
    expect(view().rows).toEqual(['A door', 'Body match only'])
    await ask('a door')
    expect(view()).toEqual({ rows: ['A door'], busy: true, moving: true, failed: [] })
  })

  it.each([
    ['open', false],
    ['door', true],
    ['trebi 7', true],
  ])('tells if the first row for "%s" can still change while it looks', async (query, moving) => {
    const { ask, view } = setup([item('A door')])
    await ask(query)
    expect(view()).toMatchObject({ busy: true, moving })
  })

  it.each(['trebi-7', 'trebi 7', '7 TREBI'])('puts the exact key "%s" before the commands', async (query) => {
    const { ask, view } = setup([item('A pull request of trebi 7', 'TREBI-7')])
    await (await ask(query)).answer([item('The ticket', 'TREBI-7'), item('Follow TREBI-7', 'TREBI-9')])
    expect(view().rows[0]).toBe('The ticket')
  })

  it('puts the tickets before the lists, but what has exactly the name before the tickets', async () => {
    const { ask, view } = setup([
      item('A setting', 'Rename'),
      item('Rename · oversire/cli#1'),
      item('Rename the app · oversire/cli#2'),
    ])
    await (await ask('rename')).answer([item('A ticket to rename'), item('In the body')])
    expect(view().rows).toEqual([
      'Rename · oversire/cli#1',
      'A ticket to rename',
      'Rename the app · oversire/cli#2',
      'A setting',
      'In the body',
    ])
  })

  it('tells that the search of the tickets failed, with the rows of the other sources', async () => {
    const { ask, view } = setup([item('A door')])
    await (await ask('door')).answer(new Error('500'))
    expect(view()).toEqual({ rows: ['A door'], busy: false, moving: false, failed: ['Tickets'] })
  })
})

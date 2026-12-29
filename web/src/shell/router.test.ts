import { afterAll, beforeAll, describe, expect, it, vi } from 'vitest'
import {
  arrival,
  back,
  current,
  href,
  matchRoute,
  navigate,
  setQuery,
  startRouter,
  type ViewState,
} from './router'

describe('matchRoute', () => {
  const routes = [
    '',
    'item/:key/:tab?',
    'work/:tab?',
    'work/review',
    'work/review/:key',
    'project/:key/:tab?/:sub?',
    'project/:key/map',
  ].map((path) => ({ path }))

  it.each([
    ['', '', {}],
    ['item/A-1', 'item/:key/:tab?', { key: 'A-1' }],
    ['ITEM/A-1/plan', 'item/:key/:tab?', { key: 'A-1', tab: 'plan' }],
    ['work', 'work/:tab?', {}],
    ['work/mine', 'work/:tab?', { tab: 'mine' }],
    ['work/review', 'work/review', {}],
    ['work/review/A-1', 'work/review/:key', { key: 'A-1' }],
    ['project/P/map', 'project/:key/map', { key: 'P' }],
    ['project/P/a%20b/c:d', 'project/:key/:tab?/:sub?', { key: 'P', tab: 'a b', sub: 'c:d' }],
  ])('gives the most specific route of "%s"', (path, pattern, params) => {
    expect(matchRoute(routes, path)).toEqual({ route: { path: pattern }, params })
  })

  it.each(['item', 'nope', 'item/A-1/plan/x'])('gives no route of "%s"', (path) => {
    expect(matchRoute(routes, path)).toBeUndefined()
  })
})

describe('history', () => {
  const stack: { state: unknown; url: URL }[] = [{ state: null, url: new URL('http://mbp/ui/work?f=1') }]
  let at = 0
  let pop: (e: { state: unknown }) => void = () => {}
  const go = (by: number) => {
    at += by
    pop({ state: stack[at]?.state })
  }
  let view: ViewState = { top: 0, fid: 'a' }

  beforeAll(() => {
    const set = (state: unknown, url?: string) => ({
      state,
      url: new URL(url ?? (stack[at]?.url.href as string), 'http://mbp'),
    })
    vi.stubGlobal('history', {
      get state() {
        return stack[at]?.state
      },
      replaceState: (s: unknown, _: string, url?: string) => {
        stack[at] = set(s, url)
      },
      pushState: (s: unknown, _: string, url: string) => {
        stack.splice(++at, stack.length, set(s, url))
      },
      back: () => go(-1),
    })
    vi.stubGlobal('location', {
      get pathname() {
        return stack[at]?.url.pathname
      },
      get search() {
        return stack[at]?.url.search
      },
    })
    vi.stubGlobal('addEventListener', (_: string, fn: typeof pop) => {
      pop = fn
    })
    startRouter(() => view)
  })
  afterAll(() => vi.unstubAllGlobals())

  const here = () => `${current.value.path}?${current.value.query}`

  it('reads the address, pushes a page and gives the view back on Back', () => {
    expect([here(), href('item/A-1')]).toEqual(['work?f=1', '/ui/item/A-1'])
    view = { top: 40, left: 8, fid: 'row-2' }
    navigate('item/A-1')
    expect([here(), arrival.value, stack.length]).toEqual(['item/A-1?', {}, 2])
    view = { top: 0, fid: 'a' }
    back()
    expect([here(), arrival.value]).toEqual(['work?f=1', { restore: { top: 40, left: 8, fid: 'row-2' } }])
  })

  it('replaces the entry for a query, a redirect and the same address', () => {
    const before = arrival.value
    setQuery({ f: undefined, q: 'x y' })
    expect([here(), arrival.value === before, stack.length]).toEqual(['work?q=x+y', true, 2])
    navigate('work?q=x+y')
    navigate('runs', { replace: true })
    expect([here(), at, stack.length]).toEqual(['runs?', 0, 2])
  })

  it('goes Home on Back from the first entry', () => {
    back()
    expect([here(), at]).toEqual(['?', 0])
  })
})

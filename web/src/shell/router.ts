import { batch, type ReadonlySignal, signal } from '@preact/signals'

const BASE = '/ui/'

export type Location = { path: string; query: URLSearchParams }
// The view state of a history entry, for Back: the scroll position and the focused data-fid.
export type ViewState = { top: number; left?: number; fid?: string }
export type Arrival = { restore?: ViewState }

const location$ = signal<Location>({ path: '', query: new URLSearchParams() })
const arrival$ = signal<Arrival | undefined>(undefined)
export const current: ReadonlySignal<Location> = location$
// A new value for each navigation: push, redirect and Back. setQuery gives none.
export const arrival: ReadonlySignal<Arrival | undefined> = arrival$

type Entry = { key: number; depth: number }
const views = new Map<number, ViewState>()
let entry: Entry = { key: 0, depth: 0 }
let nextKey = 0
let snapshot: () => ViewState = () => ({ top: 0 })
let elsewhere: (to: string) => boolean = () => false

function read(): Location {
  const path = location.pathname.startsWith(BASE) ? location.pathname.slice(BASE.length) : ''
  return { path: path.replace(/\/+$/, ''), query: new URLSearchParams(location.search) }
}

function onPop(e: PopStateEvent): void {
  views.set(entry.key, snapshot())
  entry = (e.state as Entry | null) ?? { key: nextKey++, depth: 0 }
  const restore = views.get(entry.key)
  batch(() => {
    location$.value = read()
    arrival$.value = restore ? { restore } : {}
  })
}

// newTab opens a page in a different tab. It gives false when the page stays here.
export function startRouter(view: () => ViewState, newTab?: (to: string) => boolean): () => void {
  snapshot = view
  elsewhere = newTab ?? (() => false)
  nextKey = Date.now() // a reload keeps the state of older entries
  const state = history.state as Entry | null
  entry = state ?? { key: nextKey++, depth: 0 }
  history.replaceState(entry, '')
  history.scrollRestoration = 'manual'
  location$.value = read()
  addEventListener('popstate', onPop)
  return () => removeEventListener('popstate', onPop)
}

export function href(to: string): string {
  return BASE + to
}

export function navigate(to: string, o: { replace?: boolean } = {}): void {
  if (!o.replace && elsewhere(to)) return
  const url = href(to)
  if (o.replace || url === location.pathname + location.search) {
    history.replaceState(entry, '', url)
  } else {
    views.set(entry.key, snapshot())
    entry = { key: nextKey++, depth: entry.depth + 1 }
    history.pushState(entry, '', url)
  }
  batch(() => {
    location$.value = read()
    arrival$.value = {}
  })
}

export function setQuery(patch: Record<string, string | undefined>): void {
  const query = new URLSearchParams(location.search)
  for (const [key, value] of Object.entries(patch)) {
    if (value === undefined) query.delete(key)
    else query.set(key, value)
  }
  const text = query.toString()
  history.replaceState(entry, '', location.pathname + (text ? `?${text}` : ''))
  location$.value = read()
}

// Never leaves the app: the first entry goes to Home.
export function back(): void {
  if (entry.depth > 0) history.back()
  else navigate('', { replace: true })
}

export type Match<R> = { route: R; params: Record<string, string> }

const segments = (path: string) => path.split('/').filter(Boolean)

function decode(s: string): string {
  try {
    return decodeURIComponent(s)
  } catch {
    return s
  }
}

function params(pattern: string[], path: string[]): Record<string, string> | undefined {
  if (path.length > pattern.length) return undefined
  const out: Record<string, string> = {}
  for (const [i, part] of pattern.entries()) {
    const value = path[i]
    if (!part.startsWith(':')) {
      // The head of a link can have any case.
      if (value?.toLowerCase() !== part.toLowerCase()) return undefined
      continue
    }
    const optional = part.endsWith('?')
    if (value === undefined) {
      if (!optional) return undefined
      continue
    }
    out[part.slice(1, optional ? -1 : undefined)] = decode(value)
  }
  return out
}

// The pattern with more literal segments wins. Then the pattern with fewer parameters wins.
export function matchRoute<R extends { path: string }>(routes: R[], path: string): Match<R> | undefined {
  let best: (Match<R> & { score: number }) | undefined
  for (const route of routes) {
    const pattern = segments(route.path)
    const found = params(pattern, segments(path))
    if (!found) continue
    const literals = pattern.filter((p) => !p.startsWith(':')).length
    const score = literals * 100 - (pattern.length - literals)
    if (!best || score > best.score) best = { route, params: found, score }
  }
  return best && { route: best.route, params: best.params }
}

// Two patterns with the same shape match the same paths.
export function shape(pattern: string): string {
  return segments(pattern)
    .map((p) => (p.startsWith(':') ? ':' : p.toLowerCase()))
    .join('/')
}

// Tabs and filters of a page keep the first segment and the required parameters.
export function samePage(routes: { path: string }[], a: string, b: string): boolean {
  const page = (to: string) => {
    const path = to.split('?')[0] ?? ''
    const found = matchRoute(routes, path)
    const required = segments(found?.route.path ?? '').filter((p) => p.startsWith(':') && !p.endsWith('?'))
    return JSON.stringify([segments(path)[0]?.toLowerCase(), required.map((p) => found?.params[p.slice(1)])])
  }
  return page(a) === page(b)
}

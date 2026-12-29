import { signal } from '@preact/signals'
import { expect, it } from 'vitest'
import { areas } from './areas'
import { type NavEntry, type PageArea, Registry } from './registry'

const view = () => null
const entry = (id: string, order: number): NavEntry => ({ id, to: id, label: id, section: 'main', order })

it('has no two equal routes in the pages of the app', () => {
  expect(() => new Registry(areas)).not.toThrow()
})

it.each([
  ['artifacts/view/x', 'artifacts/view/:id'],
  ['artifacts/ACME', 'artifacts/:project?'],
])('gives %s the route %s', (path, pattern) => {
  expect(new Registry(areas).match(path)?.route.path).toBe(pattern)
})

it('fails for two routes of the same pattern', () => {
  const two = [{ routes: [{ path: 'item/:key', view }] }, { routes: [{ path: 'item/:id?', view }] }]
  expect(() => new Registry(two)).toThrow('item/:id?')
})

it('lets an area replace a route and an entry of the shell', () => {
  const shell: PageArea = {
    routes: [
      { path: '', view },
      { path: 'more', view },
    ],
    nav: [entry('home', 10)],
  }
  const home = { path: '', view: () => null }
  const later = signal<NavEntry[]>([])
  const r = new Registry([{ routes: [home], nav: later }, { nav: [entry('work', 20)] }], shell)
  expect(r.match('')?.route).toBe(home)
  expect(r.match('more')).toBeDefined()
  expect(r.nav.value.map((e) => e.id)).toEqual(['home', 'work'])
  later.value = [{ ...entry('home', 10), label: 'Mine' }]
  expect(r.nav.value.map((e) => e.label)).toEqual(['Mine', 'work'])
})

it('tells which pages exist, and orders the tabs of a slot', () => {
  const tab = (id: string, order: number) => ({ slot: 'work' as const, id, label: id, order, view })
  const r = new Registry([
    { routes: [{ path: 'work/:tab?', view }] },
    { tabs: [tab('review', 30), tab('lanes', 20)], routes: [{ path: 'runs/:filter?', view }] },
  ])
  expect(r.slotTabs('work').map((t) => t.id)).toEqual(['lanes', 'review'])
  expect(r.slotTabs('item')).toEqual([])
  expect(['work', 'runs', 'work/review', 'work/mine', 'prs'].map((p) => r.has(p))).toEqual([
    true,
    true,
    true,
    false,
    false,
  ])
})

it('orders the tabs of a project and of an epic', () => {
  const r = new Registry(areas)
  const ids = (slot: 'project' | 'epic') => r.slotTabs(slot).map((t) => t.id)
  expect(ids('project')).toEqual([
    'summary',
    'epics',
    'items',
    'board',
    'map',
    'timeline',
    'queue',
    'settings',
  ])
  expect(ids('epic')).toEqual(['overview', 'steps', 'items', 'map', 'changes', 'usage', 'time', 'timeline'])
})

import { describe, expect, it } from 'vitest'
import type { EpicView } from '../../api/wire/work'
import { drawEpic, epicPlan } from './epicMap'
import { layout } from './layout'
import { type MapEntry, menuEntries } from './mapMenu'
import { drawMap, type MapNode, PlanModel, startClosed, tipFacts } from './mapModel'
import { type Fixture, planOf } from './planFixture'

const items: Record<string, Fixture> = {
  'OV-1': { epic: 'a', critical: true },
  'OV-2': { epic: 'a', start: 2, blockers: ['OV-1'], external: ['SLING-9'], critical: true },
  'OV-3': { epic: 'a', start: 2, blockers: ['OV-1'] },
  'OV-4': { epic: 'b', start: 4, blockers: ['OV-2'], blocks: ['SLING-12'] },
}
const model = new PlanModel(planOf(items, ['a', 'b']))
const l = layout(model.plan, 'epics')

describe('the map', () => {
  it.each([
    ['right', 'OV-1', 'OV-2'], // the critical dependent first
    ['left', 'OV-4', 'OV-2'],
    ['left', 'OV-3', 'OV-1'],
    ['down', 'OV-2', 'OV-3'],
    ['up', 'OV-3', 'OV-2'],
    ['left', 'OV-1', undefined],
    ['right', 'SLING-9', 'OV-2'],
  ] as const)('the arrow %s from %s goes to %s', (dir, from, to) => {
    expect(model.next(drawMap(model, l, new Set()).nodes, from, dir)).toBe(to)
  })

  it.each([
    ['OV-2', ['OV-1', 'OV-2', 'OV-4', 'SLING-9']],
    ['OV-4', ['OV-1', 'OV-2', 'OV-4', 'SLING-12']],
    ['SLING-9', ['OV-2', 'SLING-9']],
  ])('the chain of %s has its blockers and its dependents', (key, chain) => {
    expect(model.chain(key)).toEqual(chain)
  })

  it('draws each link, and a closed lane as ticks', () => {
    const open = drawMap(model, l, new Set())
    expect(open.lines.map((x) => `${x.from} ${x.to} ${x.kind}`).sort()).toEqual([
      'OV-1 OV-2 critical',
      'OV-1 OV-3 within',
      'OV-2 OV-4 cross',
      'OV-4 SLING-12 outside',
      'SLING-9 OV-2 outside',
    ])
    expect(open.lanes.map((x) => [x.name, x.count, x.note])).toEqual([
      ['Other projects', '2 links', ''],
      ['Epic a', '3 open items', '2 on the critical path'],
      ['Epic b', '1 open item', '2 days of slack'],
    ])
    const closed = drawMap(model, l, new Set(['a']))
    expect(closed.ticks.map((t) => t.key)).toEqual(['OV-1', 'OV-2', 'OV-3'])
    expect(closed.nodes.map((n) => n.key)).toEqual(['SLING-9', 'OV-4', 'SLING-12'])
  })

  it.each([
    [
      'an item with slack',
      'OV-4',
      [
        ['Forecast', 'Nov 6 to Nov 7, 2 days of slack'],
        ['Waits for', 'OV-2'],
        ['Unblocks', 'SLING-12'],
        ['Epic', 'Epic b'],
      ],
    ],
    [
      'an item on the critical path',
      'OV-1',
      [
        ['Forecast', 'Nov 2 to Nov 3'],
        ['Unblocks', 'OV-2, OV-3'],
        ['Epic', 'Epic a'],
      ],
    ],
  ])('gives the facts of the tooltip of %s', (_, key, facts) => {
    expect(tipFacts(model, key)).toEqual(facts)
  })

  it('starts the lanes off the critical path closed when more than 300 items are open', () => {
    const many = Object.fromEntries(
      Array.from({ length: 301 }, (_, n) => [`OV-${n + 1}`, { epic: n ? 'b' : 'a', critical: !n }]),
    )
    const large = new PlanModel(planOf(many, ['a', 'b']))
    expect([...startClosed(large, layout(large.plan, 'epics'))]).toEqual(['b'])
    expect([...startClosed(model, l)]).toEqual([])
  })

  it('says the facts of a node to a screen reader', () => {
    expect(model.spoken('OV-2')).toBe('OV-2, Title OV-2, waits for 1, SLING-9, Nov 4 to Nov 5, critical')
    expect(model.spoken('SLING-9')).toBe('SLING-9, item, SLING, state unknown')
  })

  const labels = (entries: MapEntry[]) =>
    entries.flatMap((e) => (e === 'separator' ? [] : [e.disabled ? `(${e.label})` : e.label]))

  it.each([
    [
      'one item',
      ['OV-3'],
      true,
      [
        'Plan',
        'Ship',
        'One session…',
        'Open the item',
        '(Add to queue)',
        'Pin first',
        'Add a blocker…',
        'Select its chain',
        'Copy the key',
      ],
    ],
    ['one item with no write', ['OV-3'], false, ['Open the item', 'Select its chain', 'Copy the key']],
    [
      'an item of another project',
      ['SLING-9'],
      true,
      ['Open the item', 'Select its chain', 'Remove the link', 'Copy the key'],
    ],
    [
      'many items',
      ['SLING-9', 'OV-1', 'OV-3'],
      true,
      [
        'Plan 2 together (1 of SLING is left out)',
        'Ship 2 in map order (1 of SLING is left out)',
        'Add 1 to the queue',
        'Pin first',
        'Select their chains',
        'Copy the keys',
        'Clear',
      ],
    ],
  ])('gives the menu of %s', (_, selection, write, want) => {
    expect(labels(menuEntries({ model, selection, write, queued: new Set(['OV-3']) }))).toEqual(want)
  })

  it('removes a link in the direction of the wait', () => {
    const acts = menuEntries({ model, selection: ['SLING-12'], write: true, queued: new Set() })
    expect(acts.find((e) => e !== 'separator' && e.act.do === 'unlink')).toMatchObject({
      act: { do: 'unlink', from: 'SLING-12', to: 'OV-4' },
    })
  })
})

const linksOf = (text: string) =>
  text.split(' ').map((pair) => {
    const [from = '', to = ''] = pair.split('>')
    return { from, to }
  })

// The nodes that cover a node of the same column.
const covered = (nodes: MapNode[]) =>
  nodes.filter((a) => nodes.some((b) => a !== b && a.x === b.x && Math.abs(a.y - b.y) <= a.h))

describe('the map of an epic', () => {
  it.each([
    ['a chain with far links', 'a b c d', 'a>b b>c c>d a>c a>d', 'a>b b>c c>d a>c a>d', 0],
    ['an item before its one dependent', 'a b c d', 'a>b b>c d>c', 'a>b b>c d>c', 0],
    ['items with no link', 'a b c d', 'a>b', 'a>b', 2],
    ['a cycle', 'a b c', 'a>b b>c c>a', 'a>b b>c', 0],
    ['no link at all', 'a b', 'a>a', '', 2],
  ])('draws %s', (_, keys, links, drawn, alone) => {
    const d = drawEpic(keys.split(' '), linksOf(links))
    const x = new Map(d.nodes.map((n) => [n.key, n.x]))
    const want = drawn ? linksOf(drawn) : []
    expect([...x.keys()].sort()).toEqual(keys.split(' '))
    // Each drawn link has one arrow, at the item that waits, and its blocker is in a column before it.
    const arrows = d.lines.filter((l) => l.arrow).map((l) => `${l.from}>${l.to.join()}`)
    expect(arrows.sort()).toEqual(want.map((l) => `${l.from}>${l.to}`).sort())
    expect(want.filter((l) => (x.get(l.from) ?? 0) >= (x.get(l.to) ?? 0))).toEqual([])
    expect(covered(d.nodes)).toEqual([])
    // The items with no link are below the heading of their block.
    const linked = new Set(d.lines.flatMap((l) => [l.from, ...l.to]))
    const below = d.nodes.filter((n) => !linked.has(n.key) && n.y > (d.alone?.y ?? d.height))
    expect([d.alone?.count ?? 0, below.length]).toEqual([alone, alone])
    expect(d.nodes.filter((n) => n.y + n.h > d.height || n.x + n.w > d.width)).toEqual([])
  })

  it('gives the far links of one item one track', () => {
    const d = drawEpic(['a', 'b', 'c', 'd'], linksOf('a>b b>c c>d a>c a>d'))
    expect(d.lines.filter((l) => !l.arrow).map((l) => [l.from, l.to])).toEqual([
      ['a', ['c', 'd']],
      ['a', ['d']],
    ])
  })

  const members = [
    { key: 'OV-0', title: 'Zero', state: 'done' },
    { key: 'OV-1', title: 'One', state: 'done' },
    { key: 'OV-2', title: 'Two', state: 'waits' },
    { key: 'OV-3', title: 'Three', state: 'ready' },
    { key: 'OV-4', title: 'Four', state: 'ready' },
  ]
  const links = linksOf('OV-0>OV-1 OV-1>OV-2')
  const epic = { id: 'a', title: 'Epic a', members, links } as unknown as EpicView
  const plan = planOf({ 'OV-2': { epic: 'a', blockers: ['OV-7'] }, 'OV-7': { epic: 'b' } }, ['a'])
  const full = new PlanModel(epicPlan(plan, epic))

  it('adds the done items with their links, and keeps the blockers outside the epic', () => {
    expect([full.blockers('OV-1'), full.dependents('OV-1')]).toEqual([['OV-0'], ['OV-2']])
    expect(full.blockers('OV-2')).toEqual(['OV-7', 'OV-1'])
  })

  it('gives the words of a done item', () => {
    expect(tipFacts(full, 'OV-1')).toEqual([
      ['Waited for', 'OV-0'],
      ['Unblocked', 'OV-2'],
      ['Epic', 'Epic a'],
    ])
    expect(full.spoken('OV-1')).toBe('OV-1, One, done, waited for 0')
    expect([full.word('OV-1'), full.slackNote('OV-1')]).toEqual(['Done', ''])
  })

  it.each([
    ['right', 'OV-0', 'OV-1'],
    ['left', 'OV-2', 'OV-1'],
    ['left', 'OV-0', undefined],
    ['right', 'OV-3', 'OV-4'], // two items with no link
    ['left', 'OV-4', 'OV-3'],
  ] as const)('the arrow %s from %s goes to %s', (dir, from, to) => {
    const keys = members.map((m) => m.key)
    expect(full.next(drawEpic(keys, links).nodes, from, dir)).toBe(to)
  })

  it('takes the links on the way to an item and from it', () => {
    const path = new PlanModel(planOf({ a: {}, b: { blockers: ['a'] }, c: { blockers: ['a', 'b'] } })).onPath(
      'b',
    )
    expect([path('a', 'b'), path('b', 'c'), path('a', 'c')]).toEqual([true, true, false])
  })
})

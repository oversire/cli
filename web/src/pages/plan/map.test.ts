import { describe, expect, it } from 'vitest'
import { layout } from './layout'
import { type MapEntry, menuEntries } from './mapMenu'
import { doneItem, drawMap, PlanModel, startClosed, tipFacts } from './mapModel'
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

  it.each([0, 3, 41])('draws %i done items at the left of Today', (n) => {
    const done = Array.from({ length: n }, (_, i) => doneItem(`OV-${i + 10}`, 'Done', 'a'))
    const full = drawMap(model, l, new Set(), done)
    const open = drawMap(model, l, new Set())
    expect(full.done).toHaveLength(n)
    expect(full.done.every((d) => d.x + d.w < full.today)).toBe(true)
    expect(Math.max(0, ...full.done.map((d) => d.y))).toBeLessThan(full.height)
    expect(full.nodes.map((d) => d.x - full.today)).toEqual(open.nodes.map((d) => d.x - open.today))
    expect(full.today > open.today).toBe(n > 0)
    expect(full.lines.map((x) => x.kind)).toEqual(open.lines.map((x) => x.kind))
    expect(full.lanes.at(-1)?.name).toBe('Open items')
    // The arrow goes from the first day to the done items.
    expect(model.next([...full.done, ...full.nodes], 'OV-1', 'left') !== undefined).toBe(n > 0)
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

  it('gives no forecast and no slack for a done item', () => {
    const done = new PlanModel(planOf({ 'OV-9': { epic: 'a', state: 'done' } }, ['a']))
    expect(tipFacts(done, 'OV-9')).toEqual([['Epic', 'Epic a']])
    expect([done.word('OV-9'), done.slackNote('OV-9')]).toEqual(['Done', ''])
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

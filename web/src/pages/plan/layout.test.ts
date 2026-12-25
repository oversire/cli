import { describe, expect, it } from 'vitest'
import { type Grouping, layout } from './layout'
import { type Fixture, planOf } from './planFixture'

type Case = {
  name: string
  items: Record<string, Fixture>
  epics?: string[]
  grouping?: Grouping
  step?: number
  lanes: [id: string, keys: string[], rows: number][]
  days: number
}

const mixed = {
  'OV-1': { epic: 'a', external: ['SLING-40'] },
  'OV-4': { epic: 'a', start: 2, blockers: ['OV-1'] },
  'OV-2': { epic: 'b' },
  'OV-3': {},
}
const outside = {
  'OV-1': { epic: 'e', days: 4 },
  'OV-2': { epic: 'e', start: 4, blockers: ['OV-1'], external: ['SLING-40'] },
}

// The cases of PlanMapLayoutTests of the app, and one for an item of one day.
const cases: Case[] = [
  {
    name: 'the lanes are other, each epic, then no epic',
    items: mixed,
    epics: ['a', 'b'],
    lanes: [
      ['other', ['SLING-40'], 1],
      ['a', ['OV-1', 'OV-4'], 1],
      ['b', ['OV-2'], 1],
      ['none', ['OV-3'], 1],
    ],
    days: 4,
  },
  {
    name: 'one graph has one lane for the project',
    items: mixed,
    epics: ['a', 'b'],
    grouping: 'one',
    lanes: [
      ['other', ['SLING-40'], 1],
      ['all', ['OV-1', 'OV-2', 'OV-3', 'OV-4'], 3],
    ],
    days: 4,
  },
  {
    name: 'a start before today sits on today',
    items: {
      'OV-1': { epic: 'e', days: 4 },
      'OV-2': { epic: 'e', start: 4, blockers: ['OV-1'] },
      'OV-3': { epic: 'e', start: -3, days: 2, state: 'working' },
    },
    epics: ['e'],
    lanes: [['e', ['OV-1', 'OV-3', 'OV-2'], 2]],
    days: 6,
  },
  {
    name: 'a fork takes the free rows nearest to its blocker, and a tie takes the lower row',
    items: {
      'OV-1': { epic: 'e' },
      'OV-2': { epic: 'e', start: 2, blockers: ['OV-1'] },
      'OV-3': { epic: 'e', start: 2, blockers: ['OV-1'] },
      'OV-4': { epic: 'e', start: 4, blockers: ['OV-2', 'OV-3'] },
    },
    epics: ['e'],
    lanes: [['e', ['OV-1', 'OV-2', 'OV-3', 'OV-4'], 2]],
    days: 6,
  },
  {
    name: 'an outside blocker sits two days before its target',
    items: outside,
    epics: ['e'],
    lanes: [
      ['other', ['SLING-40'], 1],
      ['e', ['OV-1', 'OV-2'], 1],
    ],
    days: 6,
  },
  {
    name: 'no outside day is before today, and an outside dependent sits at the end of its blocker',
    items: { 'OV-1': { epic: 'e', days: 3, external: ['TREBI-7'], blocks: ['SLING-41'] } },
    epics: ['e'],
    lanes: [
      ['other', ['TREBI-7', 'SLING-41'], 1],
      ['e', ['OV-1'], 1],
    ],
    days: 3,
  },
  {
    name: 'a done item gets no place, and an epic with done items only gets no lane',
    items: {
      'OV-1': { epic: 'e' },
      'OV-2': { epic: 'e', state: 'done' },
      'OV-3': { epic: 'd', state: 'done' },
      'OV-4': { state: 'done' },
    },
    epics: ['e', 'd'],
    lanes: [['e', ['OV-1'], 1]],
    days: 2,
  },
  { name: 'a plan with no open item has no lane', items: { 'OV-1': { state: 'done' } }, lanes: [], days: 1 },
  {
    name: 'a chain on one day stacks down',
    items: {
      'OV-1': { epic: 'e', state: 'working', blockers: ['OV-2'] },
      'OV-2': { epic: 'e', state: 'working' },
    },
    epics: ['e'],
    lanes: [['e', ['OV-2', 'OV-1'], 2]],
    days: 2,
  },
  {
    name: 'a node of the next day does not take the row of its blocker',
    items: {
      'OV-1': { epic: 'e', days: 1 },
      'OV-2': { epic: 'e', start: 1, blockers: ['OV-1'] },
    },
    epics: ['e'],
    lanes: [['e', ['OV-1', 'OV-2'], 2]],
    days: 3,
  },
]

describe('layout', () => {
  it.each(cases)('$name', ({ items, epics, grouping, step, lanes, days }) => {
    const l = layout(planOf(items, epics), grouping ?? 'epics', step)
    expect(l.lanes.map((x) => [x.id, x.keys, x.rows])).toEqual(lanes)
    expect(l.days).toBe(days)
  })

  it('places each node on its forecast start', () => {
    const at = (step?: number) => {
      const l = layout(planOf(outside, ['e']), 'epics', step)
      return ['SLING-40', 'OV-1', 'OV-2'].map((k) => [l.places.get(k)?.day, l.places.get(k)?.row])
    }
    expect(at()).toEqual([
      [2, 0],
      [0, 0],
      [4, 0],
    ])
    expect(at(1)[0]).toEqual([3, 0])
  })
})

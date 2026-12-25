import { describe, expect, it } from 'vitest'
import { PlanModel } from './mapModel'
import { planOf } from './planFixture'
import { epicSub, rowLabel, timelineRows } from './timelineModel'

const plan = planOf(
  {
    'OV-1': { epic: 'a', start: 2, blockers: ['OV-2'] },
    'OV-2': { epic: 'a', critical: true },
    'OV-3': { epic: 'a', state: 'done' },
    'OV-4': { start: -20, days: 30, state: 'working' },
  },
  ['a'],
)
plan.epics = [{ id: 'a', name: 'Epic a', done: 1, total: 3, due: '2026-11-04', late: 2 }]
const model = new PlanModel(plan)

const lines = (folded: string[]) =>
  timelineRows(model, new Set(folded)).rows.map((r) =>
    r.kind === 'epic' ? [r.name, epicSub(r), r.bar] : [r.key, r.bar.from, r.bar.length],
  )

describe('the timeline', () => {
  it('shows whole weeks from a Monday before the first start', () => {
    const t = timelineRows(model, new Set())
    // Today is Monday, Nov 2. The first start is 20 days before it.
    expect([t.today, t.days, t.ticks[0], t.ticks[3]]).toEqual([
      21,
      63,
      { day: 0, label: 'Oct 12' },
      { day: 21, label: 'Nov 2' },
    ])
  })

  it('has one row for each epic and each open item, by start', () => {
    expect(lines([])).toEqual([
      ['Epic a', '1/3 · ▲ 2d late', { from: 21, length: 4 }],
      ['OV-2', 21, 2],
      ['OV-1', 23, 2],
      ['No epic', '', { from: 1, length: 30 }],
      ['OV-4', 1, 30],
    ])
    const [epic, item] = timelineRows(model, new Set()).rows
    expect(epic?.kind === 'epic' && epic.due).toEqual({ day: 24, label: 'Nov 4' })
    expect(epic && rowLabel(model, epic)).toBe('Epic a, 1 of 3 done, 2 days late, due Nov 4')
    expect(item && rowLabel(model, item)).toBe('OV-2, Title OV-2, Nov 2 to Nov 3, sets the end')
  })

  it('hides the items of a folded epic', () => {
    expect(lines(['a']).map((l) => l[0])).toEqual(['Epic a', 'No epic', 'OV-4'])
  })
})

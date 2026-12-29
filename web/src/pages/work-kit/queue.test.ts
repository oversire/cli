import { expect, it } from 'vitest'
import type { QueueProject } from '../../api/wire/plan'
import { nextRows, waitRows } from './queue'

const entry = (key: string, more: object = {}) => ({ key, title: key, pinned: false, why: 'ready', ...more })
const row = (key: string, why: string, more: object = {}) => ({
  key,
  title: key,
  why,
  unblocks: 0,
  ...more,
})

const project: QueueProject = {
  key: 'OV',
  name: 'OverSire',
  slots: 2,
  autopilot: { project: 'OV', slots: 2, state: 'off' },
  lane: {
    running: [{ key: 'OV-1', title: 'OV-1' }],
    entries: [
      entry('OV-2', { pinned: true }),
      entry('OV-3', { pinned: true }),
      entry('OV-4', { waits: 'OV-2 starts first.' }), // only the order
      entry('OV-5', { held: true, waits: 'Plan first' }),
    ],
    pins: ['OV-2', 'OV-3'],
    startWhen: 'slot',
    afterPlan: 'ship',
  },
  order: [
    row('OV-1', 'critical'),
    row('OV-4', 'critical', { unblocks: 2 }),
    row('OV-6', 'slack', { slack: 3 }),
    row('OV-7', 'slack', { slack: 1, hold: 'No spec' }),
    row('OV-8', 'slack', { slack: 1 }),
  ],
  needs: [],
  merged: [],
  suggestions: [],
}

it('has the entries with no hold, then the rest of the map order', () => {
  expect(nextRows(project).map((r) => [r.key, r.entry, r.why, r.short])).toEqual([
    ['OV-2', true, 'Pinned', 'Pinned'],
    ['OV-3', true, 'Pinned', 'Pinned'],
    ['OV-4', true, 'Sets the end date, unblocks 2', 'Sets the end date'],
    ['OV-6', false, '3 days of slack', '3 days of slack'],
    ['OV-8', false, '1 day of slack', '1 day of slack'],
  ])
  expect(waitRows(project).map((r) => [r.key, r.text])).toEqual([
    ['OV-5', 'Plan first'],
    ['OV-7', 'No spec'],
  ])
})

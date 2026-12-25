import { describe, expect, it } from 'vitest'
import type { AutopilotStatus } from '../../api/wire/app-call'
import type { QueueProject } from '../../api/wire/plan'
import {
  acceptCall,
  autopilotWords,
  moveCall,
  nextRows,
  startCalls,
  stopWords,
  todayQuery,
  waitRows,
} from './queue'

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
  ],
  needs: [],
  merged: [],
  suggestions: [],
}

describe('the queue', () => {
  it('has the entries with no hold, then the rest of the map order', () => {
    expect(nextRows(project).map((r) => [r.key, r.entry, r.why])).toEqual([
      ['OV-2', true, 'Pinned'],
      ['OV-3', true, 'Pinned'],
      ['OV-4', true, 'Sets the end, unblocks 2'],
      ['OV-6', false, '3 days of slack'],
    ])
    expect(waitRows(project).map((r) => [r.key, r.text])).toEqual([
      ['OV-5', 'Plan first'],
      ['OV-7', 'No spec'],
    ])
  })

  it.each<[string, -1 | 1, unknown]>([
    ['OV-2', 1, ['queue.move', { key: 'OV-2', by: 1 }]],
    ['OV-3', -1, ['queue.move', { key: 'OV-3', by: -1 }]],
    ['OV-2', -1, undefined], // the first pin
    ['OV-3', 1, undefined], // no pin below it
    ['OV-6', -1, undefined], // not pinned
  ])('moves %s by %d among the pins', (key, by, call) => {
    expect(moveCall(nextRows(project), key, by)).toEqual(call)
  })

  it('adds an item of the map order before it starts it', () => {
    expect(startCalls({ key: 'OV-6', entry: false }).map((c) => c[0])).toEqual(['queue.add', 'queue.start'])
    expect(startCalls({ key: 'OV-2', entry: true })).toEqual([['queue.start', { key: 'OV-2' }]])
  })

  it('leaves out the unchecked lines of a suggestion', () => {
    const lines = [0, 1, 2].map((index) => ({ index, text: '', reason: '' }))
    expect(acceptCall('s1', lines, new Set([1]))).toEqual(['plan.accept', { id: 's1', drop: [1] }])
  })

  const now = new Date(2026, 10, 2, 12, 0)
  const later = new Date(2026, 10, 2, 14, 0).toISOString()
  it.each<[Partial<AutopilotStatus>, string, string]>([
    [
      { state: 'off' },
      'Autopilot off',
      'An item starts only when you start it. The order and the pins stay.',
    ],
    [
      { state: 'paused', until: later, running: [{ key: 'OV-1' }] },
      'Paused until 14:00',
      'No new item starts. 1 running step finishes.',
    ],
    [
      { state: 'paused', pausedBy: 'all', allPausedUntil: later },
      'All projects paused until 14:00',
      'No new item starts.',
    ],
    [
      { state: 'on', limited: [{ agent: 'claude', resetsAt: later }] },
      'Autopilot on',
      'claude is at its account limit until 14:00. A new start that uses it waits.',
    ],
  ])('says the state %o', (status, title, body) => {
    expect(autopilotWords({ project: 'OV', slots: 2, state: 'on', ...status }, now)).toMatchObject({
      title,
      body,
    })
  })

  it('gives a word to each stop, and reads the events of today', () => {
    expect([stopWords('merge-conflict').word, stopWords('new-stop').word]).toEqual([
      'Merge conflict',
      'new-stop',
    ])
    expect(todayQuery('OV', now)).toMatchObject({
      project: 'OV',
      since: new Date(2026, 10, 2).toISOString(),
    })
  })
})

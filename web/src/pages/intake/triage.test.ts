import { describe, expect, it } from 'vitest'
import type { EnhanceView, IntakeRow } from '../../api/wire/intake'
import {
  applyCall,
  beside,
  changeLabel,
  DECISIONS,
  decision,
  discardCall,
  headline,
  mergeCall,
  nextAfter,
  sides,
  suggestion,
  todayCount,
  when,
} from './triage'

const row = (id: string, more: Partial<IntakeRow> = {}): IntakeRow => ({
  createdAt: '2026-12-01T10:00:00Z',
  id,
  project: 'ACME',
  status: 'pending',
  title: id,
  tracker: 'Plane',
  workItemId: `w-${id}`,
  ...more,
})

const view: EnhanceView = {
  at: '2026-12-01T10:00:00Z',
  target: 'ACME-7',
  project: 'ACME',
  title: 'Export',
  state: 'ready',
  original: 'It fails.',
  result: {
    verdict: 'duplicate',
    description: 'The export fails.\n\n## Original note\n\nIt fails.',
    priority: 'high',
    labels: ['bug'],
    relations: [],
    findings: ['ACME-2 has the same cause.'],
  },
  changes: [
    { id: 'description', kind: 'description', value: 'New', old: 'It fails.' },
    { id: 'priority', kind: 'priority', value: 'high', old: 'none' },
    { id: 'duplicate', kind: 'duplicate', value: 'ACME-2' },
  ],
}

describe('the decisions of an item', () => {
  const calls = {
    accept: { id: 'intake.accept', args: { project: 'ACME', id: 'i1' } },
    merge: undefined,
    decline: { id: 'intake.decline', args: { project: 'ACME', id: 'i1' } },
    queue: { id: 'intake.accept', args: { project: 'ACME', id: 'i1', queue: true } },
    snooze: { id: 'intake.snooze', args: { project: 'ACME', id: 'i1', days: 1 } },
  }

  it.each(DECISIONS)('sends the call of $label (key $key)', ({ id }) => {
    expect(id === 'merge' ? undefined : decision(id, row('i1'))).toEqual(calls[id])
  })

  it('has one key for each decision', () => {
    expect(DECISIONS.map((d) => d.key)).toEqual(['1', '2', '3', 'q', 'h'])
  })

  it('merges into a key', () => {
    expect(mergeCall(row('i1'), ' acme-2 ').args).toEqual({ project: 'ACME', id: 'i1', of: 'ACME-2' })
  })

  it('shows the next item, else the one before', () => {
    const rows = [row('a'), row('b'), row('c')]
    expect(nextAfter(rows, 'b')?.id).toBe('c')
    expect(nextAfter(rows, 'c')?.id).toBe('b')
    expect(nextAfter([row('a')], 'a')).toBeUndefined()
    expect(beside(rows, 'a', -1)).toBeUndefined()
    expect(beside(rows, 'a', 1)?.id).toBe('b')
  })
})

describe('the texts of the page', () => {
  it.each([
    [0, 'The intake is empty'],
    [1, '1 item needs a decision'],
    [4, '4 items need a decision'],
  ])('%i items', (n, text) => {
    expect(headline(n)).toBe(text)
  })

  it('counts the items of today and gives their age', () => {
    const now = new Date('2026-12-03T12:00:00Z')
    const rows = [row('a'), row('b', { createdAt: '2026-12-03T11:00:00Z' })]
    expect(todayCount(rows, now)).toBe(1)
    expect(rows.map((r) => when(r.createdAt, now.getTime()))).toEqual(['2 d', '1 h'])
  })

  it('suggests what the Enhance found', () => {
    expect(suggestion(view)).toMatchObject({
      decide: 'merge',
      title: 'Duplicate: Merge into',
      reason: 'ACME-2 has the same cause.',
      tags: ['high', 'bug'],
      duplicate: 'ACME-2',
    })
    expect(suggestion({ ...view, state: 'running' })).toBeUndefined()
  })
})

describe('the Enhance review', () => {
  it('shows the old and the new text', () => {
    expect(sides(view)).toEqual({ now: 'It fails.', next: 'The export fails.' })
    expect(view.changes.map(changeLabel)).toEqual(['New description', 'Priority high', 'Duplicate of ACME-2'])
  })

  it.each([
    { name: 'apply all', unchecked: [], how: 'apply' as const, args: {} },
    {
      name: 'skip a line and accept',
      unchecked: ['priority'],
      how: 'accept' as const,
      args: { skip: ['priority'], accept: true },
    },
    { name: 'accept and queue', unchecked: [], how: 'queue' as const, args: { queue: true } },
  ])('$name', ({ unchecked, how, args }) => {
    expect(applyCall(view, new Set(unchecked), how)).toEqual({
      id: 'enhance.apply',
      args: { target: 'ACME-7', ...args },
    })
  })

  it('discards with no change and no accept', () => {
    expect(discardCall(view).args).toEqual({
      target: 'ACME-7',
      skip: ['description', 'priority', 'duplicate'],
    })
  })
})

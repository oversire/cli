import { describe, expect, it } from 'vitest'
import type { Group } from '../../../api/wire/daemon'
import type { Runbook, RunbookStep } from '../../../api/wire/runbook'
import { machineRows, move, recoverCommand, repair, sameBook, testOrder } from './model'

const member = (machine: string, version: string, lastSeen?: string) => ({
  machine,
  host: `${machine}.local`,
  version,
  addrs: [],
  joinedAt: '2026-12-01T00:00:00Z',
  port: 7690,
  roles: [],
  ...(lastSeen && { lastSeen }),
})

const group: Group = {
  id: 'g',
  name: 'My machines',
  home: 'mbp',
  version: 1,
  devices: [],
  removed: [],
  revoked: [],
  members: [member('top', '0.3.1'), member('mbp', '0.3.2', '2026-12-25T10:00:00Z')],
}

const load = { machine: 'top', running: 1, slots: 4, queued: 0, takeRemote: true }

describe('the machines', () => {
  it('puts the home first and marks an old version and the slots', () => {
    const rows = machineRows(group, [{ machine: 'top', online: true, load }], 'mbp')
    expect(rows.map((r) => [r.name, r.home, r.here, r.online, r.behind, r.slots])).toEqual([
      ['mbp', true, true, true, false, undefined],
      ['top', false, false, true, true, { used: 1, total: 4 }],
    ])
  })

  it.each([
    ['2026-12-25T10:14:00Z', undefined],
    ['2026-12-25T10:20:00Z', 'oversire group recover-home --from mbp'],
  ])('gives a member the recovery command at %s', (now, command) => {
    expect(recoverCommand(machineRows(group, [], 'top'), 'top', Date.parse(now))).toBe(command)
  })

  it.each([
    [
      ['top', 'gone'],
      ['mbp', 'top'],
      ['top', 'mbp'],
    ],
    [[], ['mbp', 'top'], ['mbp', 'top']],
  ])('keeps the saved test order %j', (saved, machines, out) => {
    expect(testOrder(saved, machines)).toEqual(out)
  })
})

describe('the runbook editor', () => {
  const step = (id: string, more: Partial<RunbookStep> = {}): RunbookStep => ({
    id,
    name: id,
    agent: 'claude',
    prompt: '{done}',
    ...more,
  })
  const review = { fix: 'fixes', rounds: 2 }

  it('drops a review that has no later fix step, and a pause before the first step', () => {
    const steps = [step('plan'), step('review', { review }), step('fixes', { pauseBefore: true })]
    expect(repair(steps)).toEqual(steps)
    expect(repair(move(steps, 2, -1))).toEqual([
      step('plan'),
      step('fixes', { pauseBefore: true }),
      step('review'),
    ])
    expect(repair(move(steps, 2, -1).slice(1))[0]).toEqual(step('fixes'))
  })

  it.each([
    [{ name: 'B' }, false],
    [{ steps: [step('a', { pauseBefore: false })] }, true],
    [{ steps: [step('a', { agent: 'codex' })] }, false],
  ])('knows a change: %j', (change, same) => {
    const book: Runbook = { id: 'ship', name: 'A', steps: [step('a')] }
    expect(sameBook(book, { ...book, ...change })).toBe(same)
  })
})

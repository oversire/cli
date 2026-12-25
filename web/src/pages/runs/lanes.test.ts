import { describe, expect, it } from 'vitest'
import type { VerifyRun, VerifySpan } from '../../api/wire/verify-run'
import { jobStrip, pickJob } from './ciText'
import { liveStrip, partStrip } from './lanes'

const T = Date.parse('2026-12-01T10:00:00Z')
const at = (s: number) => new Date(T + s * 1000).toISOString()

const run = (more: Partial<VerifyRun> = {}): VerifyRun => ({
  command: 'go test ./...',
  full: false,
  id: 'vr_1',
  key: 'k',
  machine: 'mini',
  queuedAt: at(0),
  repo: 'cli',
  requester: 'mbp',
  startedAt: at(0),
  state: 'running',
  tool: 'go test',
  ...more,
})

const span = (name: string, more: Partial<VerifySpan> = {}): VerifySpan => ({
  name,
  state: 'passed',
  ...more,
})

describe('partStrip', () => {
  // Each block is "name lane start-end", in seconds.
  it.each<[string, VerifySpan[], string[], string | undefined]>([
    [
      'places timed spans in the lowest free lane',
      [
        span('a', { startedAt: at(0), durationMs: 4000 }),
        span('b', { startedAt: at(1), state: 'running' }),
        span('c', { startedAt: at(5), durationMs: 1000 }),
      ],
      ['a 0 0-4', 'b 1 1-', 'c 0 5-6'],
      undefined,
    ],
    [
      'packs spans with a duration only into as many lanes as their sum needs',
      [span('a', { durationMs: 8000 }), span('b', { durationMs: 6000 }), span('c', { durationMs: 2000 })],
      ['a 0 0-8', 'b 1 0-6', 'c 1 6-8'],
      'The start times are not known.',
    ],
  ])('%s', (_, spans, want, note) => {
    const parts = partStrip(run(), spans, T + 10_000)
    if (parts.kind !== 'strip') throw new Error(parts.kind)
    const got = parts.blocks.map(
      (b) => `${b.id} ${b.lane} ${(b.start - T) / 1000}-${b.end === undefined ? '' : (b.end - T) / 1000}`,
    )
    expect(got.sort()).toEqual(want)
    expect(parts.note).toBe(note)
  })

  it('marks the usual end, and keeps it in the range', () => {
    const parts = partStrip(
      run({ usualMs: 40_000 }),
      [span('a', { startedAt: at(0), durationMs: 1000 })],
      T + 5000,
    )
    if (parts.kind !== 'strip' || parts.range === 'live') throw new Error(parts.kind)
    expect(parts.marks).toEqual([{ at: T + 40_000, label: 'Usual end' }])
    expect(parts.range.from).toBe(T)
    expect(parts.range.to).toBeGreaterThan(T + 40_000)
  })

  it.each<[string, Partial<VerifyRun>, VerifySpan[], string]>([
    [
      'the test map only',
      { selection: { mode: 'some', units: [{ key: 'a', name: 'a', state: 'run' }] } },
      [],
      'cells',
    ],
    ['cached parts only', {}, [span('a', { state: 'cached' })], 'cells'],
    ['nothing', {}, [], 'bar'],
  ])('shows %s with no strip', (_, more, spans, kind) => {
    expect(partStrip(run(more), spans, T + 1000).kind).toBe(kind)
  })
})

describe('liveStrip', () => {
  const now = T + 3_600_000
  const load = { machine: 'mini', queued: 0, running: 1, slots: 2, takeRemote: true }

  it('gives a lane for each slot, and one for each CI run that goes on', () => {
    const strip = liveStrip(
      [
        { machine: 'mini', online: true, load },
        { machine: 'top', online: false },
      ],
      [
        run({ startedAt: at(3590), usualMs: 20_000 }),
        run({ id: 'vr_old', state: 'passed', startedAt: at(0), endedAt: at(9) }),
        run({ id: 'vr_new', state: 'failed', startedAt: at(3500), endedAt: at(3550) }),
        run({ id: 'vr_wait', state: 'queued' }),
      ],
      [
        {
          attempt: 1,
          branch: 'main',
          event: 'push',
          id: '7',
          name: 'ci',
          repo: 'o/cli',
          sha: 'a',
          status: 'in_progress',
          startedAt: at(3500),
          etaS: 200,
          updatedAt: at(3500),
          url: '',
        },
      ],
      now,
    )
    expect(strip.lanes.map((l) => l.label)).toEqual([
      'mini · 1 of 2 slots',
      'mini · slot 2',
      'top · offline',
      'GitHub',
    ])
    expect(strip.blocks.map((b) => [b.id, b.lane, b.state])).toEqual([
      ['v:vr_new', 'mini:0', 'fail'],
      ['v:vr_1', 'mini:0', 'run'],
      ['c:o/cli:7', 'c:o/cli:7', 'run'],
    ])
    expect(strip.blocks.at(-1)?.usualEnd).toBe(T + 3_700_000)
  })
})

describe('the jobs of a CI run', () => {
  const jobs = [
    {
      id: '1',
      name: 'lint',
      status: 'completed',
      conclusion: 'success',
      steps: [{ name: 'run', conclusion: 'success', startedAt: at(1), completedAt: at(3) }],
    },
    {
      id: '2',
      name: 'test',
      status: 'in_progress',
      steps: [{ name: 'run', startedAt: at(2), status: 'in_progress' }, { name: 'later' }],
    },
    { id: '3', name: 'e2e', status: 'completed', conclusion: 'failure' },
  ]

  it.each<[string | undefined, number, string]>([
    ['1', 3, '1'],
    [undefined, 3, '3'],
    [undefined, 2, '2'],
    ['gone', 1, '1'],
  ])('shows the job %s of %i jobs as %s', (chosen, count, want) => {
    expect(pickJob(jobs.slice(0, count), chosen)?.id).toBe(want)
  })

  it('gives a lane for each job, and a block for each step with a time', () => {
    const strip = jobStrip(jobs, T + 10_000)
    expect(strip?.lanes.map((l) => l.label)).toEqual(['lint', 'test', 'e2e'])
    expect(strip?.blocks.map((b) => [b.id, b.state])).toEqual([
      ['1:0', 'pass'],
      ['2:0', 'run'],
    ])
    expect(strip?.range).toMatchObject({ from: T + 1000 })
  })
})

import { describe, expect, it } from 'vitest'
import type { VerifyLog } from '../../api/wire/verify-run'
import { LogPoll } from './logPoll'

type Read = { after: number; tail: number | undefined; signal: AbortSignal }

const reply = (next: number, data = 'x', done = false): VerifyLog => ({ data, done, next, run: 'vr_1' })

// A daemon that answers from a list, and a clock that the test moves.
function fake(answers: (VerifyLog | Error)[], took = 0, tail?: number) {
  const reads: Read[] = []
  const waits: number[] = []
  const got: string[] = []
  let now = 0
  const poll = new LogPoll(
    {
      read: (after, tail, signal) => {
        reads.push({ after, tail, signal })
        const answer = answers.shift()
        now += took
        if (!answer) return new Promise(() => undefined) // a long poll with no news
        return answer instanceof Error ? Promise.reject(answer) : Promise.resolve(answer)
      },
      sleep: async (ms) => void waits.push(ms),
      now: () => now,
    },
    { reply: (r) => got.push(r.data), error: (e) => got.push((e as Error).message) },
    tail,
  )
  const settle = () => new Promise((done) => setTimeout(done, 0))
  return { poll, reads, waits, got, settle }
}

describe('LogPoll', () => {
  const full = 256 * 1024
  it.each<[string, (VerifyLog | Error)[], number, number[]]>([
    ['waits 250 ms after a small reply', [reply(10)], 0, [250]],
    ['reads on at once after a full reply', [reply(full)], 0, []],
    ['waits 2 s after a quick empty reply', [reply(0, '')], 100, [2000]],
    ['waits 250 ms after an empty reply that took long', [reply(0, '')], 30_000, [250]],
    [
      'backs off after errors, then starts again',
      [...Array.from({ length: 5 }, () => new Error('no')), reply(1), new Error('no')],
      0,
      [1000, 2000, 5000, 10_000, 10_000, 250, 1000],
    ],
  ])('%s', async (_, answers, took, want) => {
    const f = fake(answers, took)
    f.poll.show(true)
    await f.settle()
    expect(f.waits).toEqual(want)
  })

  it('reads the tail first, and then on from the last byte', async () => {
    const f = fake([reply(900), reply(905)], 0, 16)
    f.poll.show(true)
    await f.settle()
    expect(f.reads.map((r) => [r.after, r.tail])).toEqual([
      [0, 16],
      [900, undefined],
      [905, undefined],
    ])
  })

  it('stops the read of a hidden tab, and goes on when the tab shows', async () => {
    const f = fake([reply(10)])
    f.poll.show(true)
    await f.settle()
    f.poll.show(false)
    expect(f.reads.at(-1)?.signal.aborted).toBe(true)
    f.poll.show(true)
    await f.settle()
    expect(f.reads.at(-1)).toMatchObject({ after: 10 })
    expect(f.reads.at(-1)?.signal.aborted).toBe(false)
  })

  it('stops when the run is done', async () => {
    const f = fake([reply(10), reply(10, '', true)])
    f.poll.show(true)
    await f.settle()
    f.poll.show(false)
    f.poll.show(true)
    await f.settle()
    expect(f.reads).toHaveLength(2)
    expect(f.got).toEqual(['x', ''])
  })
})

import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { Delayed } from './answers'

beforeEach(() => vi.useFakeTimers())
afterEach(() => vi.useRealTimers())

const answer = () => {
  const delayed = new Delayed()
  const send = vi.fn(async () => {})
  delayed.hold('q1', send)
  return { delayed, send }
}

it('sends an answer after 5 s, and holds its question until then', async () => {
  const { delayed, send } = answer()
  await vi.advanceTimersByTimeAsync(4999)
  expect([send.mock.calls.length, delayed.held.value.has('q1')]).toEqual([0, true])
  await vi.advanceTimersByTimeAsync(1)
  expect([send.mock.calls.length, delayed.held.value.has('q1')]).toEqual([1, false])
  expect(delayed.undo('q1')).toBe(false)
})

it('does not send an answer after Undo', async () => {
  const { delayed, send } = answer()
  expect(delayed.undo('q1')).toBe(true)
  await vi.advanceTimersByTimeAsync(6000)
  expect([send.mock.calls.length, delayed.held.value.size]).toEqual([0, 0])
})

it('sends at once on a flush, one time', async () => {
  const { delayed, send } = answer()
  delayed.flush()
  await vi.advanceTimersByTimeAsync(6000)
  expect(send).toHaveBeenCalledTimes(1)
})

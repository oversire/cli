import { afterAll, beforeAll, expect, it, vi } from 'vitest'
import { ApiError } from './client'
import { FakeSocket, fakeSocket } from './fakeSocket'
import { live } from './live'
import { reloadLive, resource } from './resource'

beforeAll(() => {
  vi.stubGlobal('location', new URL('http://mbp:7690/ui/'))
  vi.stubGlobal('WebSocket', fakeSocket())
  live.start()
  FakeSocket.last().open()
})
afterAll(() => vi.unstubAllGlobals())

// A load that the test ends by hand.
function loader() {
  const calls: { signal: AbortSignal; end(v: number): void; fail(e: unknown): void }[] = []
  const load = (signal: AbortSignal) => new Promise<number>((end, fail) => calls.push({ signal, end, fail }))
  return { calls, load }
}
const settle = () => new Promise((r) => setTimeout(r, 0))

it('loads on first use, one at a time plus one queued', async () => {
  const { calls, load } = loader()
  const r = resource('queue', load, { poke: true, mirror: (f) => f.kind === 'item' })
  expect(resource('queue', load, {})).toBe(r)
  expect(calls).toHaveLength(0)
  const release = r.use()
  expect([calls.length, r.loading.value]).toEqual([1, true])
  FakeSocket.last().frame('{"type":"poke"}')
  FakeSocket.last().frame('{"type":"mirror","kind":"item"}')
  FakeSocket.last().frame('{"type":"mirror","kind":"run"}')
  expect(calls).toHaveLength(1)
  calls[0]?.end(1)
  await settle()
  expect([calls.length, r.data.value]).toEqual([2, 1])
  calls[1]?.end(2)
  await settle()
  expect([calls.length, r.data.value, r.loading.value]).toEqual([2, 2, false])
  release()
  release()
  FakeSocket.last().frame('{"type":"poke"}')
  expect(calls).toHaveLength(2)
})

it('keeps the old data when a reload fails', async () => {
  const { calls, load } = loader()
  const r = resource('fail', load, {})
  const release = r.use()
  calls[0]?.end(7)
  await settle()
  const done = r.reload()
  calls[1]?.fail(new ApiError(500, 'boom'))
  await done
  expect([r.data.value, r.error.value?.message]).toEqual([7, 'boom'])
  release()
})

it('reloads each live resource after a reconnect and on demand, and aborts on release', async () => {
  vi.useFakeTimers()
  const { calls, load } = loader()
  const release = resource('live', load, {}).use()
  calls[0]?.end(1)
  await vi.advanceTimersByTimeAsync(0)
  FakeSocket.last().close()
  await vi.advanceTimersByTimeAsync(1000)
  FakeSocket.last().open()
  expect(calls).toHaveLength(2)
  calls[1]?.end(2)
  await vi.advanceTimersByTimeAsync(0)
  const done = reloadLive()
  expect(calls).toHaveLength(3)
  release()
  expect(calls[2]?.signal.aborted).toBe(true)
  calls[2]?.fail(new DOMException('stop', 'AbortError'))
  await done
  expect(resource('live', load, {}).error.value).toBeUndefined()
  vi.useRealTimers()
})

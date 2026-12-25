import { afterAll, beforeAll, expect, it, vi } from 'vitest'
import { ApiError, get } from './client'
import { FakeSocket, fakeSocket } from './fakeSocket'
import { live } from './live'
import { forget, reloadLive, resource } from './resource'

beforeAll(() => {
  vi.stubGlobal('location', new URL('http://mbp:7690/ui/'))
  vi.stubGlobal('WebSocket', fakeSocket())
  live.start()
  FakeSocket.last().open()
  hello('b')
})
afterAll(() => vi.unstubAllGlobals())

// A load that the test ends by hand.
function loader() {
  const calls: { signal: AbortSignal; end(v: number): void; fail(e: unknown): void }[] = []
  const load = (signal: AbortSignal) => new Promise<number>((end, fail) => calls.push({ signal, end, fail }))
  return { calls, load }
}
const settle = () => new Promise((r) => setTimeout(r, 0))

const give = (frame: object) => FakeSocket.last().frame(JSON.stringify(frame))
const hello = (boot: string) => give({ t: 'hello', version: '1', epoch: 'e', boot, head: 0, state: {} })

it('loads on first use, one at a time plus one queued', async () => {
  const { calls, load } = loader()
  const r = resource('queue', load, ['state/sessions', 'kind/item.*'])
  expect(resource('queue', load, [])).toBe(r)
  expect(calls).toHaveLength(0)
  const release = r.use()
  expect([calls.length, r.loading.value]).toEqual([1, true])
  give({ t: 'state', state: { sessions: 1 } })
  give({ t: 'event', seq: 1, kind: 'item.created' })
  give({ t: 'event', seq: 2, kind: 'ci.completed' })
  expect(calls).toHaveLength(1)
  calls[0]?.end(1)
  await settle()
  expect([calls.length, r.data.value]).toEqual([2, 1])
  calls[1]?.end(2)
  await settle()
  expect([calls.length, r.data.value, r.loading.value]).toEqual([2, 2, false])
  forget()
  expect(r.data.value).toBe(2)
  release()
  release()
  give({ t: 'state', state: { sessions: 2 } })
  expect(calls).toHaveLength(2)
  forget()
  expect(r.data.value).toBeUndefined()
})

it('gives the trace of a change to the calls of the load', async () => {
  const sent: string[] = []
  vi.stubGlobal('fetch', async (_url: string, init: RequestInit) => {
    sent.push((init.headers as Record<string, string>).traceparent ?? '')
    return new Response('{}')
  })
  const release = resource('traced', (signal) => get('/v1/a', { signal }), ['kind/item.*']).use()
  await settle()
  give({ t: 'event', seq: 3, kind: 'item.created', trace: 'a'.repeat(32) })
  await settle()
  expect(sent.map((h) => h.split('-')[1] === 'a'.repeat(32))).toEqual([false, true])
  release()
})

it('keeps the old data when a reload fails', async () => {
  const { calls, load } = loader()
  const r = resource('fail', load, [])
  const release = r.use()
  calls[0]?.end(7)
  await settle()
  const done = r.reload()
  calls[1]?.fail(new ApiError(500, 'boom'))
  await done
  expect([r.data.value, r.error.value?.message]).toEqual([7, 'boom'])
  release()
})

it('loads again after a new start of the daemon and on demand, and aborts on release', async () => {
  vi.useFakeTimers()
  const { calls, load } = loader()
  const failed = loader()
  const release = resource('live', load, ['state/feed']).use()
  const releaseFailed = resource('down', failed.load, []).use()
  calls[0]?.end(1)
  failed.calls[0]?.fail(new ApiError(0, 'no connection'))
  await vi.advanceTimersByTimeAsync(0)
  const reconnect = async (boot: string) => {
    FakeSocket.last().close()
    await vi.advanceTimersByTimeAsync(1000)
    FakeSocket.last().open()
    hello(boot)
  }
  // With no change of the daemon, only a load that failed runs again.
  await reconnect('b')
  expect([calls.length, failed.calls.length]).toEqual([1, 2])
  failed.calls[1]?.end(1)
  await vi.advanceTimersByTimeAsync(0)
  await reconnect('c')
  expect([calls.length, failed.calls.length]).toEqual([2, 3])
  calls[1]?.end(2)
  failed.calls[2]?.end(2)
  await vi.advanceTimersByTimeAsync(0)
  releaseFailed()
  const done = reloadLive()
  expect(calls).toHaveLength(3)
  release()
  expect(calls[2]?.signal.aborted).toBe(true)
  calls[2]?.fail(new DOMException('stop', 'AbortError'))
  await done
  expect(resource('live', load, []).error.value).toBeUndefined()
  vi.useRealTimers()
})

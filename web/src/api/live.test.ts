import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { FakeSocket, fakeSocket } from './fakeSocket'
import { Live } from './live'

beforeEach(() => {
  vi.useFakeTimers({ now: 1000 })
  vi.stubGlobal('location', new URL('http://mbp:7690/ui/'))
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

function start() {
  const live = new Live(fakeSocket, globalThis)
  live.start()
  return live
}

it('connects, pings and gives each frame to its subscribers', () => {
  const live = start()
  const seen: unknown[] = []
  const stop = live.subscribe('poke', (f) => seen.push(f.head))
  const ws = FakeSocket.last()
  expect([ws.url, live.connection.value]).toEqual(['ws://mbp:7690/v1/connect', 'connecting'])
  ws.open()
  vi.advanceTimersByTime(60_000)
  expect(ws.sent).toEqual(['ping', 'ping'])
  ws.frame('pong')
  expect(live.lastFrame.value).toBeUndefined()
  ws.frame('{"type":"store"}')
  ws.frame('{"type":"poke","head":4}')
  stop()
  ws.frame('{"type":"poke","head":5}')
  expect(seen).toEqual([4])
  expect(live.lastFrame.value).toBe(61_000)
})

it('connects again after 1 s to 30 s and tells to resync', () => {
  const live = start()
  let resyncs = 0
  live.onResync(() => resyncs++)
  FakeSocket.last().open()
  expect(resyncs).toBe(0)
  for (const delay of [1000, 2000, 4000, 8000, 16_000, 30_000, 30_000]) {
    const before = FakeSocket.count()
    FakeSocket.last().close()
    expect(live.connection.value).toBe('closed')
    vi.advanceTimersByTime(delay - 1)
    expect(FakeSocket.count()).toBe(before)
    vi.advanceTimersByTime(1)
    expect(FakeSocket.count()).toBe(before + 1)
  }
  FakeSocket.last().open()
  expect([resyncs, live.connection.value]).toEqual([1, 'open'])
  FakeSocket.last().close()
  vi.advanceTimersByTime(1000)
  expect(live.connection.value).toBe('connecting')
})

it.each([
  ['a session that stays', 200, '{"access":"answer"}', { sockets: 1, reload: 0 }],
  ['an error of the daemon', 500, '{}', { sockets: 1, reload: 0 }],
  ['no session', 401, '{"error":"unauthorized"}', { sockets: 0, reload: 0 }],
  ['a home that moved', 409, '{"error":"moved","home":"mini"}', { sockets: 0, reload: 1 }],
])('reads the session again after a revoke: %s', async (_name, status, body, want) => {
  const reload = vi.fn()
  vi.stubGlobal('location', Object.assign(new URL('http://mbp:7690/ui/'), { reload }))
  vi.stubGlobal('history', { replaceState: () => {} })
  const fetch = vi.fn(async (_url: string) => new Response(body, { status }))
  vi.stubGlobal('fetch', fetch)
  start()
  const before = FakeSocket.count()
  FakeSocket.last().open()
  FakeSocket.last().close(4001)
  await vi.advanceTimersByTimeAsync(1000)
  expect(fetch.mock.calls.map((c) => c[0])).toEqual(['/v1/web/session'])
  expect({ sockets: FakeSocket.count() - before, reload: reload.mock.calls.length }).toEqual(want)
})

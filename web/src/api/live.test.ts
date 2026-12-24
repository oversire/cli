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

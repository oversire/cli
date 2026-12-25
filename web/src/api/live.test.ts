import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { FakeSocket, fakeSocket } from './fakeSocket'
import { type Change, Live, matches, type Topic } from './live'
import type { FeedEvent, FeedHead } from './wire/stream'

beforeEach(() => {
  vi.useFakeTimers({ now: 1000 })
  vi.stubGlobal('location', new URL('http://mbp:7690/ui/'))
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

function start(head?: FeedHead) {
  const live = new Live(fakeSocket, globalThis)
  if (head) live.prime(head)
  live.start()
  return live
}

// Opens the last socket with the hello of the daemon.
function open(hello: object = {}) {
  const ws = FakeSocket.last()
  const give = (f: object) => ws.frame(JSON.stringify(f))
  ws.open()
  give({ t: 'hello', version: '1', epoch: 'e', boot: 'b', head: 5, state: {}, ...hello })
  const subs = () => ws.sent.filter((m) => m !== 'ping').map((m) => JSON.parse(m))
  return { ws, give, subs }
}

// Counts the changes of the topics.
function watch(live: Live, ...topics: Topic[]) {
  const seen: Change[] = []
  const stop = live.watch(topics, (c) => seen.push(c))
  return { seen, stop }
}

const row = (seq: number, more: Partial<FeedEvent> = {}): FeedEvent => ({
  t: 'event',
  seq,
  kind: 'ci.completed',
  ...more,
})

it('sends one sub for all watchers and gives each change to its watchers', async () => {
  const live = start()
  const item = watch(live, 'item/x-1', 'state/feed')
  const ci = watch(live, 'kind/ci.*')
  const t = open()
  await vi.advanceTimersByTimeAsync(0)
  expect([live.version.value, live.connection.value]).toEqual(['1', 'open'])
  expect(t.ws.url).toBe('ws://mbp:7690/v1/stream')
  expect(t.subs()).toEqual([{ sub: ['item/x-1', 'kind/ci.*'], after: 5, epoch: 'e', state: true }])

  t.give(row(6, { item: 'X-1', trace: 'abc' }))
  t.give(row(7, { kind: 'turn.ended' }))
  t.give({ t: 'state', state: { feed: 1 } })
  t.give({ t: 'state', state: { feed: 1 } })
  expect([item.seen.map((c) => c.trace), ci.seen.length]).toEqual([['abc', undefined], 1])

  vi.advanceTimersByTime(60_000)
  expect(t.ws.sent.slice(1)).toEqual(['ping', 'ping'])
  t.give({ t: 'pong', seq: 9 })
  expect(live.lastFrame.value).toBe(1000)
  // A known topic sends nothing. A new set of topics goes out one time, after the last row.
  watch(live, 'kind/ci.*')
  ci.stop()
  await Promise.resolve()
  expect(t.subs()).toHaveLength(1)
  watch(live, 'session/s1')
  const git = watch(live, 'kind/git.*')
  await Promise.resolve()
  expect(t.subs()[1]).toMatchObject({ sub: ['item/x-1', 'kind/ci.*', 'kind/git.*', 'session/s1'], after: 9 })
  git.stop()
  for (let i = 0; i < 200; i++) watch(live, `item/A-${i}`)
  await Promise.resolve()
  expect(t.subs().at(-1).sub).toEqual(['kind/*'])
})

it('continues at its place after a reconnect', () => {
  const live = start({ epoch: 'e', boot: 'b', head: 3, state: { feed: 1 } })
  let resets = 0
  live.onReset(() => resets++)
  const feed = watch(live, 'state/feed')
  const store = watch(live, 'state/store')
  const ci = watch(live, 'kind/ci.*')
  const counts = () => [feed.seen.length, store.seen.length, ci.seen.length, resets]

  // A change between the load of the session and the socket is not lost.
  let t = open({ state: { feed: 1, store: 1 } })
  expect([t.subs()[0].after, counts()]).toEqual([3, [0, 1, 0, 0]])
  t.give({ t: 'live', seq: 4 })
  t.ws.close()
  vi.advanceTimersByTime(1000)
  t = open({ head: 20, state: { feed: 2, store: 1 } })
  expect([t.subs()[0].after, counts()]).toEqual([4, [1, 1, 0, 0]])

  // An other event log: the sub tells the old one, and the daemon answers with a gap.
  t.ws.close()
  vi.advanceTimersByTime(1000)
  t = open({ epoch: 'f', state: { feed: 2, store: 1 } })
  expect(t.subs()[0].epoch).toBe('e')
  t.give({ t: 'gap', head: 30 })
  expect(counts()).toEqual([1, 1, 1, 0])

  // A new start of the daemon starts the revisions again.
  t.ws.close()
  vi.advanceTimersByTime(1000)
  t = open({ epoch: 'f', boot: 'c', state: {} })
  expect([t.subs()[0].after, t.subs()[0].epoch, counts()]).toEqual([30, 'f', [1, 1, 1, 1]])
})

const rows: FeedEvent[] = [
  row(1, { kind: 'ticket.made', item: 'X-1', project: 'OverSire' }),
  row(2, { item: 'X-2', parent: 'X-1', machine: 'mini' }),
  row(3, { kind: 'turn.ended', session: 's1' }),
]

it.each<[Topic, number[]]>([
  ['item/x-1', [1, 2]],
  ['item/X-2', [2]],
  ['session/s1', [3]],
  ['project/oversire', [1]],
  ['machine/mini', [2]],
  ['kind/ci.completed', [2]],
  ['kind/ci.*', [2]],
  ['kind/*', [1, 2, 3]],
  ['state/feed', []],
])('matches %s as the daemon does', (topic, want) => {
  expect(rows.filter((r) => matches(topic, r)).map((r) => r.seq)).toEqual(want)
})

it('connects again after 1 s to 30 s', () => {
  const live = start()
  FakeSocket.last().open()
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
  expect(live.connection.value).toBe('open')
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

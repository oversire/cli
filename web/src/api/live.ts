import { type ReadonlySignal, signal } from '@preact/signals'
import { ApiError, streamURL } from './client'
import { loadSession, movedHome } from './session'
import type { FeedClient, FeedEvent, FeedHead, FeedHello, FeedRevisions } from './wire/stream'

// The data that changes with no event row.
export type Signal =
  | 'sessions'
  | 'feed'
  | 'store'
  | 'verify'
  | 'findings'
  | 'testmap'
  | 'runs'
  | 'reviews'
  | 'artifacts'
  | 'group'
  | 'looks'
export type Topic =
  | `item/${string}`
  | `session/${string}`
  | `project/${string}`
  | `machine/${string}`
  | `kind/${string}`
  | `state/${Signal}`
export type Change = { trace?: string | undefined; event?: FeedEvent }
export type ClientType = FeedClient['type']
export type Connection = 'connecting' | 'open' | 'closed'
type Timers = Pick<typeof globalThis, 'setTimeout' | 'clearTimeout' | 'setInterval' | 'clearInterval'>
type Watcher = { topics: readonly Topic[]; fn: (c: Change) => void }
type Frame =
  | FeedHello
  | FeedEvent
  | FeedClient
  | { t: 'state'; state: FeedRevisions }
  | { t: 'live' | 'pong'; seq: number }
  | { t: 'gap'; head: number }

const PING_EVERY = 30_000 // the daemon closes a socket that is idle for 90 s
const RETRY_FIRST = 1000
const RETRY_MAX = 30_000
const REVOKED = 4001 // the daemon ended the access of this browser, or changed it
const MAX_TOPICS = 200

// The same cases as the topics of the daemon.
export function matches(topic: Topic, e: FeedEvent): boolean {
  const slash = topic.indexOf('/')
  const value = topic.slice(slash + 1)
  switch (topic.slice(0, slash)) {
    case 'item':
      return e.item === value.toUpperCase() || e.parent === value.toUpperCase()
    case 'session':
      return e.session === value
    case 'project':
      return e.project?.toLowerCase() === value.toLowerCase()
    case 'machine':
      return e.machine === value
    case 'kind':
      if (value === '*') return true
      return value.endsWith('.*') ? e.kind.startsWith(value.slice(0, -1)) : e.kind === value
  }
  return false
}

// Live is the one socket of the daemon. A change is a hint to read again. The socket continues at the last row
// that the pages have, so a change does not get lost.
export class Live {
  private readonly state = signal<Connection>('closed')
  private readonly seen = signal<number | undefined>(undefined)
  private readonly daemon = signal<string | undefined>(undefined)
  readonly connection: ReadonlySignal<Connection> = this.state
  // The time of the last frame, in epoch milliseconds.
  readonly lastFrame: ReadonlySignal<number | undefined> = this.seen
  readonly version: ReadonlySignal<string | undefined> = this.daemon

  private readonly watchers = new Set<Watcher>()
  private readonly resets = new Set<() => void>()
  private readonly clients = new Set<{ type: ClientType; fn: (m: FeedClient) => void }>()
  private step: (text: string) => void = () => {}
  private ws: WebSocket | undefined
  private delay = RETRY_FIRST
  private started = false

  // The place in the stream: the start of the daemon, the event log, the last row and the signals.
  private boot: string | undefined
  private epoch: string | undefined
  private cursor: number | undefined
  private revisions: FeedRevisions = {}
  private greeted = false // the socket got its hello
  private subbed = '' // the topics of the last sub
  private queued = false

  constructor(
    private readonly socket: () => typeof WebSocket = () => WebSocket,
    private readonly timers: Timers = globalThis,
  ) {}

  // Gives the place of the first socket. It must be older than each first load.
  prime(head: FeedHead): void {
    if (this.boot !== undefined) return
    this.boot = head.boot
    this.epoch = head.epoch
    this.cursor = head.head
    this.revisions = { ...head.state }
  }

  watch(topics: readonly Topic[], fn: (c: Change) => void): () => void {
    const watcher = { topics, fn }
    this.watchers.add(watcher)
    this.queueSub()
    return () => {
      this.watchers.delete(watcher)
      this.queueSub()
    }
  }

  // Calls fn when the daemon started again: all data can be old.
  onReset(fn: () => void): () => void {
    this.resets.add(fn)
    return () => this.resets.delete(fn)
  }

  // A message of the daemon for this client only.
  onClient(type: ClientType, fn: (m: FeedClient) => void): () => void {
    const entry = { type, fn }
    this.clients.add(entry)
    return () => this.clients.delete(entry)
  }

  // Tells fn each change in words, for the report of a failure.
  onStep(fn: (text: string) => void): void {
    this.step = fn
  }

  // Sends a message of this client. With no open socket, it is lost.
  send(message: object): void {
    if (this.state.peek() === 'open') this.ws?.send(JSON.stringify(message))
  }

  start(): void {
    if (this.started) return
    this.started = true
    this.connect()
  }

  private connect(): void {
    this.state.value = 'connecting'
    const ws = new (this.socket())(streamURL('/v1/stream'))
    this.ws = ws
    let ping: ReturnType<typeof setInterval> | undefined
    ws.onopen = () => {
      this.delay = RETRY_FIRST
      this.state.value = 'open'
      ping = this.timers.setInterval(() => ws.send('ping'), PING_EVERY)
    }
    ws.onmessage = (m) => this.read(String(m.data))
    ws.onclose = (e) => {
      this.timers.clearInterval(ping)
      this.greeted = false
      this.state.value = 'closed'
      if (e.code === REVOKED) void this.recheck()
      else this.retry()
    }
  }

  private retry(): void {
    this.timers.setTimeout(() => this.connect(), this.delay)
    this.delay = Math.min(this.delay * 2, RETRY_MAX)
  }

  // Reads the session again before the next socket. With no session, the client opens the pair page and the
  // socket stays closed.
  private async recheck(): Promise<void> {
    try {
      await loadSession()
    } catch (err) {
      if (movedHome(err)) return location.reload() // the start check shows the new home
      if (err instanceof ApiError && err.status === 401) return
    }
    this.retry()
  }

  private read(data: string): void {
    let frame: Frame
    try {
      frame = JSON.parse(data) as Frame
    } catch {
      return
    }
    if (frame.t !== 'pong') this.seen.value = Date.now()
    switch (frame.t) {
      case 'hello':
        this.hello(frame)
        break
      case 'event':
        this.cursor = frame.seq
        this.row(frame)
        break
      case 'live':
      case 'pong':
        this.cursor = frame.seq
        break
      case 'gap':
        this.cursor = frame.head
        this.tell((t) => !t.startsWith('state/'))
        break
      case 'state':
        this.revise(frame.state)
        break
      case 'client':
        for (const c of this.clients) if (c.type === frame.type) c.fn(frame)
    }
  }

  private row(event: FeedEvent): void {
    this.step(`event ${event.kind}`)
    this.tell((t) => matches(t, event), { trace: event.trace, event })
  }

  private hello(frame: FeedHello): void {
    this.daemon.value = frame.version
    // The revisions of a new start of the daemon have no relation to the old ones.
    if (this.boot !== undefined && this.boot !== frame.boot) {
      this.revisions = { ...frame.state }
      for (const fn of this.resets) fn()
    } else if (this.boot !== undefined) this.revise(frame.state)
    else this.revisions = { ...frame.state }
    this.boot = frame.boot
    this.cursor ??= frame.head
    this.epoch ??= frame.epoch
    this.greeted = true
    // With the epoch of the cursor, the daemon tells of a gap when its event log is a different one.
    this.subscribe()
    this.epoch = frame.epoch
  }

  private revise(state: FeedRevisions): void {
    const changed = new Set<string>()
    for (const [name, revision] of Object.entries(state)) {
      if (this.revisions[name] !== revision) {
        changed.add(`state/${name}`)
        this.step(`state ${name}`)
      }
      this.revisions[name] = revision
    }
    this.tell((t) => changed.has(t))
  }

  private tell(hit: (t: Topic) => boolean, change: Change = {}): void {
    for (const w of this.watchers) if (w.topics.some(hit)) w.fn(change)
  }

  // The topics of the event rows. The signals come with no topic.
  private topics(): string[] {
    const all = new Set<string>()
    for (const w of this.watchers) for (const t of w.topics) if (!t.startsWith('state/')) all.add(t)
    return all.size > MAX_TOPICS ? ['kind/*'] : [...all].sort()
  }

  private subscribe(): void {
    const sub = this.topics()
    this.subbed = sub.join()
    this.send({ sub, after: this.cursor, epoch: this.epoch, state: true })
  }

  // The watchers of one view come together: one sub for all of them.
  private queueSub(): void {
    if (this.queued) return
    this.queued = true
    queueMicrotask(() => {
      this.queued = false
      if (this.greeted && this.topics().join() !== this.subbed) this.subscribe()
    })
  }
}

export const live = new Live()
export const connection = live.connection
export const version = live.version
export const watch = (topics: readonly Topic[], fn: (c: Change) => void): (() => void) =>
  live.watch(topics, fn)
export const onReset = (fn: () => void): (() => void) => live.onReset(fn)
export const onClient = (type: ClientType, fn: (m: FeedClient) => void): (() => void) =>
  live.onClient(type, fn)

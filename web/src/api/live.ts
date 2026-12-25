import { type ReadonlySignal, signal } from '@preact/signals'
import { ApiError, streamURL } from './client'
import { loadSession, movedHome } from './session'

// The frames of GET /v1/connect that a page uses.
export type FrameType =
  | 'artifact'
  | 'conductRun'
  | 'event'
  | 'group'
  | 'joinRequest'
  | 'joinResult'
  | 'lease'
  | 'mirror'
  | 'notice'
  | 'noticeRemoved'
  | 'openRoute'
  | 'poke'
  | 'projectLooks'
  | 'review'
  | 'runbookRun'
  | 'statusLight'
  | 'store'
  | 'testMap'
  | 'verify'
  | 'verifyFinding'
  | 'verifyPlacement'

export type Frame = { type: FrameType; [k: string]: unknown }
export type Connection = 'connecting' | 'open' | 'closed'
type Timers = Pick<typeof globalThis, 'setTimeout' | 'clearTimeout' | 'setInterval' | 'clearInterval'>

const PING_EVERY = 30_000 // the daemon closes a socket that is idle for 90 s
const RETRY_FIRST = 1000
const RETRY_MAX = 30_000
const REVOKED = 4001 // the daemon ended the access of this browser, or changed it

// Live is the one socket of the daemon. A frame is a hint to read again: the daemon drops frames for a
// slow client.
export class Live {
  private readonly state = signal<Connection>('closed')
  private readonly seen = signal<number | undefined>(undefined)
  readonly connection: ReadonlySignal<Connection> = this.state
  // The time of the last frame, in epoch milliseconds.
  readonly lastFrame: ReadonlySignal<number | undefined> = this.seen

  private readonly frames = new Set<{ type: FrameType; fn: (frame: Frame) => void }>()
  private readonly resyncs = new Set<() => void>()
  private ws: WebSocket | undefined
  private delay = RETRY_FIRST
  private opened = false
  private started = false

  constructor(
    private readonly socket: () => typeof WebSocket = () => WebSocket,
    private readonly timers: Timers = globalThis,
  ) {}

  subscribe(type: FrameType, fn: (frame: Frame) => void): () => void {
    const entry = { type, fn }
    this.frames.add(entry)
    return () => this.frames.delete(entry)
  }

  // Calls fn after each reconnect: the frames of the gap are lost.
  onResync(fn: () => void): () => void {
    this.resyncs.add(fn)
    return () => this.resyncs.delete(fn)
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
    const ws = new (this.socket())(streamURL('/v1/connect'))
    this.ws = ws
    let ping: ReturnType<typeof setInterval> | undefined
    ws.onopen = () => {
      this.delay = RETRY_FIRST
      this.state.value = 'open'
      ping = this.timers.setInterval(() => ws.send('ping'), PING_EVERY)
      if (this.opened) for (const fn of this.resyncs) fn()
      this.opened = true
    }
    ws.onmessage = (m) => this.read(String(m.data))
    ws.onclose = (e) => {
      this.timers.clearInterval(ping)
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
      return // "pong"
    }
    this.seen.value = Date.now()
    for (const s of this.frames) if (s.type === frame.type) s.fn(frame)
  }
}

export const live = new Live()
export const connection = live.connection
export const subscribe = (type: FrameType, fn: (frame: Frame) => void): (() => void) =>
  live.subscribe(type, fn)
export const onResync = (fn: () => void): (() => void) => live.onResync(fn)

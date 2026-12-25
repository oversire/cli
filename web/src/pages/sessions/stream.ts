// The protocol of GET /v1/sessions/{id}/stream as a state machine over an injected socket.
import type {
  LeaseHolder,
  SessionTurn,
  StreamClientFrame,
  StreamDaemonFrame,
  StreamSource,
} from '../../api/wire/session-stream'

export type StreamState = {
  phase: 'connecting' | 'open' | 'lost' | 'ended'
  source?: StreamSource
  writable: boolean
  resizable: boolean
  reason?: string // why it is not writable, or why there is no live stream
  cols: number
  rows: number
  holder: LeaseHolder
  ended?: string // the text of the end
  error?: string // of the last error frame
}

export const START: StreamState = {
  phase: 'connecting',
  writable: false,
  resizable: false,
  cols: 0,
  rows: 0,
  holder: 'none',
}

export type Sink = {
  change(state: StreamState): void
  // The bytes of the screen. reset starts a new screen. written() acks them.
  screen(data: Uint8Array, reset: boolean, written: () => void): void
  turns(turns: SessionTurn[]): void
  revoked(): void
}

type Timers = Pick<typeof globalThis, 'setTimeout' | 'clearTimeout'>

const DELAYS = [1000, 2000, 5000, 10_000]
const REVOKED = 4001
const SNAPSHOT = 1
const INPUT = 3
const HEADER = 9 // op, then the seq in 8 bytes
const MAX_INPUT = 512 * 1024 // the daemon reads at most 1 MiB

const ENDS: Record<string, string> = {
  exited: 'The session ended.',
  closed: 'The runtime closed the terminal.',
}

export class SessionStream {
  private state = START
  private socket: WebSocket | undefined
  private retry: ReturnType<typeof setTimeout> | undefined
  private tries = 0

  constructor(
    private readonly url: string,
    private readonly attach: StreamClientFrame,
    private readonly sink: Sink,
    private readonly make: () => typeof WebSocket = () => WebSocket,
    private readonly timers: Timers = globalThis,
  ) {}

  start(): void {
    if (!this.socket && !this.retry) this.connect()
  }

  stop(): void {
    this.timers.clearTimeout(this.retry)
    this.retry = undefined
    const socket = this.socket
    this.socket = undefined
    socket?.close(1000)
  }

  send(frame: StreamClientFrame): void {
    if (this.state.phase === 'open') this.socket?.send(JSON.stringify(frame))
  }

  // Keys for the terminal, as binary input frames.
  type(data: Uint8Array): void {
    if (this.state.phase !== 'open') return
    for (let at = 0; at < data.length; at += MAX_INPUT) {
      const part = data.subarray(at, at + MAX_INPUT)
      const frame = new Uint8Array(HEADER + part.length)
      frame[0] = INPUT
      frame.set(part, HEADER)
      this.socket?.send(frame)
    }
  }

  private set(patch: Partial<StreamState>): void {
    this.state = { ...this.state, ...patch }
    this.sink.change(this.state)
  }

  // Each handler ignores a socket that is not the current one.
  private connect(): void {
    this.retry = undefined
    const socket = new (this.make())(this.url)
    this.socket = socket
    socket.binaryType = 'arraybuffer'
    socket.onopen = () => socket.send(JSON.stringify(this.attach))
    socket.onmessage = (m) => {
      if (this.socket !== socket) return
      if (typeof m.data === 'string') this.frame(JSON.parse(m.data) as StreamDaemonFrame)
      else this.binary(socket, m.data as ArrayBuffer)
    }
    socket.onclose = (e) => {
      if (this.socket === socket) this.closed(e.code)
    }
  }

  private binary(socket: WebSocket, data: ArrayBuffer): void {
    const view = new DataView(data)
    const seq = Number(view.getBigUint64(1))
    this.sink.screen(new Uint8Array(data, HEADER), view.getUint8(0) === SNAPSHOT, () => {
      if (this.socket === socket) this.send({ type: 'ack', seq })
    })
  }

  private frame(f: StreamDaemonFrame): void {
    switch (f.type) {
      case 'attached': {
        this.tries = 0
        const { type: _, title: __, ...attached } = f
        this.set({ ...attached, reason: f.reason ?? '', phase: 'open', error: '' })
        break
      }
      case 'resized':
        this.set({ cols: f.cols, rows: f.rows })
        break
      case 'lease':
        this.set({ holder: f.holder })
        break
      case 'turns':
        this.sink.turns(f.turns)
        break
      case 'ended':
        this.set({ phase: 'ended', ended: ENDS[f.reason] ?? `The stream ended: ${f.reason}.` })
        break
      case 'error':
        // A session with no such view gets no other try.
        this.set(f.code === 'unsupported' ? { phase: 'ended', ended: f.message } : { error: f.message })
    }
  }

  private closed(code: number): void {
    this.socket = undefined
    if (code === REVOKED) {
      this.set({ phase: 'lost' })
      this.sink.revoked()
      return
    }
    if (this.state.phase === 'ended') return
    this.set({ phase: 'lost', holder: 'none' })
    const wait = DELAYS[Math.min(this.tries++, DELAYS.length - 1)]
    this.retry = this.timers.setTimeout(() => this.connect(), wait)
  }
}

// A tool turn that changes state comes again with the same seq. A new attach gives old turns again.
export function mergeTurns(old: SessionTurn[], next: SessionTurn[]): SessionTurn[] {
  const bySeq = new Map(old.map((t) => [t.seq, t]))
  for (const turn of next) bySeq.set(turn.seq, turn)
  return [...bySeq.values()].sort((a, b) => a.seq - b.seq)
}

// The text of a screen that comes as text: no escape codes.
export function screenText(data: Uint8Array): string {
  // biome-ignore lint/suspicious/noControlCharactersInRegex: the escape codes of a terminal
  return new TextDecoder().decode(data).replace(/\u001b\[[0-9;?]*[A-Za-z]|\r/g, '')
}

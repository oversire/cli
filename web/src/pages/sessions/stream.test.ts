import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { FakeSocket, fakeSocket } from '../../api/fakeSocket'
import { mergeTurns, SessionStream, type Sink, type StreamState, screenText } from './stream'

function binary(op: number, seq: number, text: string): string {
  const data = new TextEncoder().encode(text)
  const frame = new Uint8Array(9 + data.length)
  frame[0] = op
  new DataView(frame.buffer).setBigUint64(1, BigInt(seq))
  frame.set(data, 9)
  return frame.buffer as unknown as string // the fake socket types its data as text
}

function rig() {
  const seen = { state: undefined as StreamState | undefined, screens: [] as [string, boolean][], revoked: 0 }
  const written: (() => void)[] = []
  const sink: Sink = {
    change: (s) => {
      seen.state = s
    },
    screen: (data, reset, done) => {
      seen.screens.push([new TextDecoder().decode(data), reset])
      written.push(done)
    },
    turns: () => {},
    revoked: () => {
      seen.revoked++
    },
  }
  const stream = new SessionStream('ws://x', { type: 'attach', view: 'terminal' }, sink, fakeSocket)
  stream.start()
  const attach = () => {
    FakeSocket.last().open()
    FakeSocket.last().frame(
      JSON.stringify({
        type: 'attached',
        source: 'stream',
        cols: 80,
        rows: 24,
        writable: true,
        resizable: true,
      }),
    )
  }
  return { stream, seen, written, attach }
}

beforeEach(() => vi.useFakeTimers())
afterEach(() => vi.useRealTimers())

describe('the session stream', () => {
  it('turns frames into state and acks the bytes that the screen wrote', () => {
    const { seen, written, attach } = rig()
    attach()
    const socket = FakeSocket.last()
    socket.frame(binary(1, 3, 'abc'))
    socket.frame(binary(2, 5, 'de'))
    socket.frame(JSON.stringify({ type: 'lease', holder: 'other' }))
    socket.frame(JSON.stringify({ type: 'resized', cols: 100, rows: 30 }))
    expect(seen.state).toMatchObject({ phase: 'open', holder: 'other', cols: 100, rows: 30, writable: true })
    expect(seen.screens).toEqual([
      ['abc', true],
      ['de', false],
    ])
    expect(socket.sent).toEqual(['{"type":"attach","view":"terminal"}'])
    for (const done of written) done()
    expect(socket.sent.slice(1)).toEqual(['{"type":"ack","seq":3}', '{"type":"ack","seq":5}'])
  })

  it('connects again after 1, 2, 5 and each 10 s, and starts the delays again after an attach', () => {
    const { seen, attach } = rig()
    for (const wait of [1000, 2000, 5000, 10_000, 10_000]) {
      const count = FakeSocket.count()
      FakeSocket.last().close()
      expect(seen.state?.phase).toBe('lost')
      vi.advanceTimersByTime(wait - 1)
      expect(FakeSocket.count()).toBe(count)
      vi.advanceTimersByTime(1)
      expect(FakeSocket.count()).toBe(count + 1)
    }
    attach()
    const count = FakeSocket.count()
    FakeSocket.last().close()
    vi.advanceTimersByTime(1000)
    expect(FakeSocket.count()).toBe(count + 1)
  })

  it.each([
    ['the session ended', JSON.stringify({ type: 'ended', reason: 'exited' }), 1000, 'The session ended.', 0],
    [
      'no such view',
      JSON.stringify({ type: 'error', code: 'unsupported', message: 'No view.' }),
      1000,
      'No view.',
      0,
    ],
    ['the browser lost its access', undefined, 4001, undefined, 1],
  ])('does not connect again when %s', (_, frame, code, ended, revoked) => {
    const { seen, attach } = rig()
    attach()
    const count = FakeSocket.count()
    if (frame) FakeSocket.last().frame(frame)
    FakeSocket.last().close(code)
    vi.advanceTimersByTime(60_000)
    expect(FakeSocket.count()).toBe(count)
    expect(seen.state?.ended).toBe(ended)
    expect(seen.revoked).toBe(revoked)
  })

  it('sends keys as binary input frames, only while it is open', () => {
    const { stream, attach } = rig()
    stream.type(new Uint8Array([1]))
    stream.send({ type: 'interrupt' })
    attach()
    stream.type(new Uint8Array([104, 105]))
    const sent = FakeSocket.last().sent as unknown[]
    expect(sent.slice(1)).toEqual([new Uint8Array([3, 0, 0, 0, 0, 0, 0, 0, 0, 104, 105])])
    stream.stop()
    vi.advanceTimersByTime(60_000)
  })
})

it('keeps one turn for each seq, in order', () => {
  const turn = (seq: number, text: string) => ({ seq, text, role: 'user' as const, at: '' })
  expect(mergeTurns([turn(1, 'a'), turn(3, 'c')], [turn(2, 'b'), turn(3, 'done')])).toEqual([
    turn(1, 'a'),
    turn(2, 'b'),
    turn(3, 'done'),
  ])
})

it('reads a screen with no escape codes', () => {
  expect(screenText(new TextEncoder().encode('\u001b[H\u001b[2J$ ls\r\na  b'))).toBe('$ ls\na  b')
})

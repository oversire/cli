// The long poll of the log of one Verify run.
import type { VerifyLog } from '../../api/wire/verify-run'

export type LogSource = {
  // after = 0 with a tail reads the end only.
  read(after: number, tail: number | undefined, signal: AbortSignal): Promise<VerifyLog>
  sleep(ms: number, signal: AbortSignal): Promise<void>
  now(): number
}

const CHUNK = 256 * 1024 // the most data of one reply
const BACKOFF = [1000, 2000, 5000, 10_000]

export class LogPoll {
  private after = 0
  private done = false
  private failures = 0
  private abort: AbortController | undefined

  constructor(
    private readonly source: LogSource,
    private readonly on: { reply(reply: VerifyLog): void; error(err: unknown): void },
    private tail?: number,
  ) {}

  // A hidden tab stops the poll. A shown one goes on from the last byte.
  show(visible: boolean): void {
    if (!visible) {
      this.abort?.abort()
      this.abort = undefined
    } else if (!this.abort && !this.done) {
      this.abort = new AbortController()
      void this.run(this.abort.signal)
    }
  }

  private async run(signal: AbortSignal): Promise<void> {
    while (!signal.aborted && !this.done) {
      const wait = await this.once(signal)
      if (wait > 0 && !signal.aborted && !this.done)
        await this.source.sleep(wait, signal).catch(() => undefined)
    }
  }

  // One read. It gives the time to wait before the next one.
  private async once(signal: AbortSignal): Promise<number> {
    const start = this.source.now()
    let reply: VerifyLog
    try {
      reply = await this.source.read(this.after, this.tail, signal)
    } catch (err) {
      if (signal.aborted) return 0
      this.on.error(err)
      return BACKOFF[Math.min(this.failures++, BACKOFF.length - 1)] ?? 0
    }
    if (signal.aborted) return 0
    const read = reply.next - this.after
    this.failures = 0
    this.after = reply.next
    this.tail = undefined
    this.done = reply.done
    this.on.reply(reply)
    if (!reply.data && this.source.now() - start < 2000) return 2000
    // A full chunk can end some bytes early, at the border of a character.
    return read >= CHUNK - 4 ? 0 : 250
  }
}

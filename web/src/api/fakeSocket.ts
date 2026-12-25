// A fake of the WebSocket class for the tests of the live data.
export class FakeSocket {
  private static all: FakeSocket[] = []
  static last(): FakeSocket {
    const s = FakeSocket.all.at(-1)
    if (!s) throw new Error('no socket')
    return s
  }
  static count(): number {
    return FakeSocket.all.length
  }

  readonly sent: string[] = []
  onopen: (() => void) | undefined
  onmessage: ((m: { data: string }) => void) | undefined
  onclose: ((e: { code: number }) => void) | undefined

  constructor(readonly url: string) {
    FakeSocket.all.push(this)
  }

  send(data: string): void {
    this.sent.push(data)
  }
  open(): void {
    this.onopen?.()
  }
  frame(data: string): void {
    this.onmessage?.({ data })
  }
  close(code = 1006): void {
    this.onclose?.({ code })
  }
}

export const fakeSocket = () => FakeSocket as unknown as typeof WebSocket

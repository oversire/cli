// An answer goes out after a delay. Undo stops it. A tab that hides sends it at once.
// A copy of pages/home/answers.ts: a page folder imports no other page folder.
import { type ReadonlySignal, signal } from '@preact/signals'

type Waiting = { timer: ReturnType<typeof setTimeout>; send(): Promise<void> }

class Delayed {
  private readonly ids = signal<ReadonlySet<string>>(new Set())
  readonly held: ReadonlySignal<ReadonlySet<string>> = this.ids
  private readonly waiting = new Map<string, Waiting>()

  // send shows its own failure.
  hold(id: string, send: () => Promise<void>): void {
    this.ids.value = new Set([...this.ids.peek(), id])
    this.waiting.set(id, { timer: setTimeout(() => void this.out(id), 5000), send })
  }

  // False when the answer is gone already.
  undo(id: string): boolean {
    const found = this.take(id)
    if (found) this.release(id)
    return found !== undefined
  }

  flush(): void {
    for (const id of [...this.waiting.keys()]) void this.out(id)
  }

  private async out(id: string): Promise<void> {
    const found = this.take(id)
    if (!found) return
    try {
      await found.send()
    } finally {
      this.release(id)
    }
  }

  private take(id: string): Waiting | undefined {
    const found = this.waiting.get(id)
    if (found) clearTimeout(found.timer)
    this.waiting.delete(id)
    return found
  }

  private release(id: string): void {
    this.ids.value = new Set([...this.ids.peek()].filter((held) => held !== id))
  }
}

export const delayed = new Delayed()

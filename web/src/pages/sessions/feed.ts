// The screen bytes of a stream, kept until a view can show them.
export type Screen = (data: Uint8Array, reset: boolean, written: () => void) => void

export class Feed {
  private queue: Parameters<Screen>[] = []
  private screen: Screen | undefined

  readonly write: Screen = (...frame) => {
    if (this.screen) this.screen(...frame)
    else this.queue.push(frame)
  }

  to(screen: Screen | undefined): void {
    this.screen = screen
    if (screen) for (const frame of this.queue.splice(0)) screen(...frame)
  }
}

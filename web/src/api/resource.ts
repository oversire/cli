import { type ReadonlySignal, signal } from '@preact/signals'
import { useEffect } from 'preact/hooks'
import { ApiError, causes, errorText } from './client'
import { connection, onReset, type Topic, watch } from './live'

export type Resource<T> = {
  data: ReadonlySignal<T | undefined>
  error: ReadonlySignal<ApiError | undefined>
  loading: ReadonlySignal<boolean>
  reload(): Promise<void>
  use(): () => void // start; the result releases. For code outside a component (badges)
}

// The changes that make the data old.
export type On = readonly Topic[]

class Model<T> implements Resource<T> {
  readonly data = signal<T | undefined>(undefined)
  readonly error = signal<ApiError | undefined>(undefined)
  readonly loading = signal(false)

  private users = 0
  private stops: (() => void)[] = []
  private running: Promise<void> | undefined
  private again = false
  private abort: AbortController | undefined
  private cause: string | undefined // the trace of the change that the next load is for

  constructor(
    private readonly load: (signal: AbortSignal) => Promise<T>,
    private readonly on: On,
  ) {}

  // One load runs at a time. A reload during a load queues one more.
  reload(): Promise<void> {
    this.again = true
    this.running ??= this.drain()
    return this.running
  }

  use(): () => void {
    if (this.users++ === 0) this.start()
    let released = false
    return () => {
      if (released) return
      released = true
      if (--this.users === 0) this.stop()
    }
  }

  inUse(): boolean {
    return this.users > 0
  }

  private start(): void {
    let was = connection.peek()
    this.stops = [
      onReset(() => void this.reload()),
      // A load that failed with no connection runs again.
      connection.subscribe((now) => {
        if (now === 'open' && was !== 'open' && this.error.peek()) void this.reload()
        was = now
      }),
    ]
    if (this.on.length) {
      this.stops.push(
        watch(this.on, (change) => {
          this.cause = change.trace
          void this.reload()
        }),
      )
    }
    void this.reload()
  }

  private stop(): void {
    for (const stop of this.stops) stop()
    this.again = false
    this.abort?.abort()
  }

  private async drain(): Promise<void> {
    while (this.again) {
      this.again = false
      await this.once()
    }
    this.running = undefined
  }

  private async once(): Promise<void> {
    const abort = new AbortController()
    this.abort = abort
    this.loading.value = true
    if (this.cause) causes.set(abort.signal, this.cause)
    this.cause = undefined
    try {
      const data = await this.load(abort.signal)
      this.data.value = data
      this.error.value = undefined
    } catch (err) {
      // The data of before stays.
      if (!abort.signal.aborted)
        this.error.value = err instanceof ApiError ? err : new ApiError(0, errorText(err))
    }
    this.loading.value = false
  }
}

const cache = new Map<string, Model<unknown>>()

// The same key gives the same object, so Back shows the rows at once. Put each parameter in the key.
export function resource<T>(key: string, load: (signal: AbortSignal) => Promise<T>, on: On): Resource<T> {
  let r = cache.get(key) as Model<T> | undefined
  if (!r) {
    r = new Model(load, on)
    cache.set(key, r as Model<unknown>)
  }
  return r
}

export function useResource<T>(key: string, load: (signal: AbortSignal) => Promise<T>, on: On): Resource<T> {
  const r = resource(key, load, on)
  useEffect(() => r.use(), [r])
  return r
}

export async function reloadLive(): Promise<void> {
  await Promise.all([...cache.values()].filter((r) => r.inUse()).map((r) => r.reload()))
}

// Drops the data that no view uses, so the next view loads it again.
export function forget(): void {
  for (const r of cache.values()) if (!r.inUse()) r.data.value = undefined
}

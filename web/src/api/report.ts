import { effect } from '@preact/signals'
import { notices } from '../shell/notices'
import { registry } from '../shell/registry'
import { current } from '../shell/router'
import { toast } from '../ui/toast'
import { ApiError, type CallEnd, errorText, headers, newTrace, onCallEnd, userTrace } from './client'
import { connection, live, version } from './live'
import type { WebReport, WebReports } from './wire/web'

// The failures of this tab go to the log of the daemon (web.json WebReports).

type Kind = WebReport['kind']
type More = { part?: string; call?: string; status?: number; trace?: string }
type Timers = Pick<typeof globalThis, 'setTimeout'>
// False: the daemon did not take the body. The tab keeps the reports.
type Post = (body: string) => Promise<boolean>

const EVERY = 5000
const PER_CALL = 20 // of the daemon
const PER_MINUTE = 30
const KEPT = 50 // with no connection
const STEPS = 20
const MAX_BODY = 64 * 1024 // the most bytes that a browser sends with keepalive

// The message of a failure, or undefined for what is none: an ApiError (client.ts tells of it), an abort and the loop
// of ResizeObserver.
function messageOf(err: unknown): string | undefined {
  if (err instanceof ApiError || (err instanceof Error && err.name === 'AbortError')) return undefined
  const message = err instanceof Error ? `${err.name}: ${err.message}` : errorText(err)
  return message.includes('ResizeObserver loop') ? undefined : message.slice(0, 500)
}

// A URL in a stack has the host and the query. The file, the line and the column are enough.
function stackOf(err: unknown): string {
  const stack = err instanceof Error ? (err.stack ?? '') : ''
  return stack
    .replace(/\bhttps?:\/\/[^\s()]*\/([^\s()/]*?)(?:\?[^\s():]*)?(?=:\d+:\d+)/g, '$1')
    .slice(0, 4000)
}

// The words of the notice of a failure that no part of the page shows. undefined: no notice.
function noticeOf(err: unknown): { title: string; body: string } | undefined {
  if (err instanceof ApiError) {
    if (err.status === 401) return undefined // the pair page tells it
    const body =
      err.status >= 500
        ? `The daemon answered with an error (${err.status}). OverSire has the report.`
        : errorText(err)
    return { title: 'Not saved', body }
  }
  if (messageOf(err) === undefined) return undefined
  return { title: 'This action did not work', body: 'OverSire has the report.' }
}

export class Reporter {
  private readonly queue = new Map<string, WebReport>()
  private readonly steps: string[] = []
  private readonly stopped = new Map<string, WebReport>() // the last report of each part
  private readonly told = new Set<string>() // the notices of this tab
  private readonly tab = Array.from(crypto.getRandomValues(new Uint8Array(4)), (b) => b.toString(16)).join('')
  private build: string | undefined // the daemon that gave this page
  private page = 'unknown' // the route pattern
  private refused = 0
  private dropped = 0
  private online = true
  private lost = false // one lost connection gives one report
  private armed = false
  private minute = 0
  private used = 0 // the reports of this minute

  constructor(
    private readonly post: Post,
    private readonly timers: Timers = globalThis,
    private readonly now: () => number = Date.now,
    private readonly tell: typeof toast = toast,
  ) {}

  report(kind: Kind, err: unknown, more: More = {}): void {
    const message = messageOf(err)
    if (message === undefined) return
    if (kind === 'network') {
      if (this.lost) return
      this.lost = true
    }
    const stack = stackOf(err)
    const own = stack.split('\n').find((line) => /:\d+:\d+/.test(line))
    const key = [kind, more.part, message, own, more.call].join('\n')
    const same = this.queue.get(key)
    if (same) same.count++
    else {
      const report: WebReport = {
        kind,
        message,
        ...(stack ? { stack } : {}),
        route: this.page,
        trace: userTrace(),
        ...more,
        count: 1,
        before: [...this.steps],
        at: new Date(this.now()).toISOString(),
      }
      this.queue.set(key, report)
      if (more.part) this.stopped.set(more.part, report)
      const oldest = this.queue.keys().next().value
      if (this.queue.size > KEPT && oldest !== undefined) {
        this.queue.delete(oldest)
        this.dropped++
      }
    }
    this.arm()
  }

  // A failure that reached the window. The user gets one notice for each different one.
  uncaught(kind: 'error' | 'promise', err: unknown): void {
    this.report(kind, err)
    const notice = noticeOf(err)
    if (!notice) return
    const key = [notice.body, err instanceof Error ? err.message : String(err)].join('\n')
    if (this.told.has(key)) return
    this.told.add(key)
    this.tell({ ...notice, state: 'fail' })
  }

  // The text of "Copy report": what the daemon got about the part that stopped.
  text(part: string, err: unknown): string {
    const report = this.stopped.get(part)
    return [
      `OverSire web report: ${part}`,
      report?.message ?? errorText(err),
      report && `page ${report.route} · trace ${report.trace} · ${report.at}`,
      this.build && `build ${this.build}`,
      report?.before?.length && `before: ${report.before.join(' · ')}`,
      stackOf(err),
    ]
      .filter(Boolean)
      .join('\n')
  }

  // Keeps the last steps. They go with each report. A step has no query and no text of the user.
  step(text: string): void {
    this.steps.push(text)
    if (this.steps.length > STEPS) this.steps.shift()
  }

  called({ call, status, trace, error }: CallEnd): void {
    this.step(`${call} ${status}`)
    if (status === 0) this.report('network', error, { call, trace })
    else if (status >= 500) this.report('call', error, { call, status, trace })
    else if (status >= 400) this.refused++
    else this.lost = false
  }

  connected(open: boolean): void {
    this.online = open
    if (!open) return
    this.lost = false
    if (this.queue.size) this.arm()
  }

  // Sends the reports that wait, as many as one call takes.
  async flush(): Promise<void> {
    if (!this.queue.size) return
    if (this.now() - this.minute >= 60_000) {
      this.minute = this.now()
      this.used = 0
    }
    const batch = this.take()
    const sent = this.body(batch)
    const { refused, dropped } = this
    this.refused -= refused
    this.dropped -= dropped
    if (await this.post(sent)) {
      if (this.queue.size) this.arm()
      return
    }
    for (const [key, report] of batch) {
      report.count += this.queue.get(key)?.count ?? 0
      this.queue.set(key, report)
    }
    this.used -= batch.length
    this.refused += refused
    this.dropped += dropped
  }

  // Takes the reports of one call from the queue. Past the limit of the minute, it drops the rest.
  private take(): [string, WebReport][] {
    const batch: [string, WebReport][] = []
    for (const entry of this.queue) {
      if (batch.length === PER_CALL || this.used + batch.length === PER_MINUTE) break
      batch.push(entry)
      if (batch.length > 1 && new TextEncoder().encode(this.body(batch)).length > MAX_BODY) {
        batch.pop()
        break
      }
    }
    for (const [key] of batch) this.queue.delete(key)
    this.used += batch.length
    if (this.used >= PER_MINUTE) {
      this.dropped += this.queue.size
      this.queue.clear()
    }
    return batch
  }

  private body(batch: [string, WebReport][]): string {
    const out: WebReports = {
      tab: this.tab,
      reports: batch.map(([, r]) => r),
      refused: this.refused,
      dropped: this.dropped,
    }
    if (this.build) out.build = this.build
    return JSON.stringify(out)
  }

  // Listens to the failures of the page. main.tsx calls it before the first draw.
  start(): void {
    addEventListener('error', (e) => this.uncaught('error', e.error ?? e.message))
    addEventListener('unhandledrejection', (e) => this.uncaught('promise', e.reason))
    addEventListener('vite:preloadError', (e) => {
      e.preventDefault() // the import then gives no module
      notices.newVersion()
      this.report('preload', (e as Event & { payload?: unknown }).payload)
    })
    addEventListener('pagehide', () => void this.flush())
    addEventListener('click', newTrace, true)
    addEventListener('submit', newTrace, true)
    addEventListener(
      'keydown',
      (e) => {
        if (e.key === 'Enter') newTrace()
      },
      true,
    )
    onCallEnd((end) => this.called(end))
    live.onStep((text) => this.step(text))
    effect(() => this.connected(connection.value === 'open'))
    effect(() => {
      this.build ??= version.value
    })
    effect(() => {
      const pattern = registry().match(current.value.path)?.route.path
      this.page = pattern === '' ? 'home' : (pattern ?? 'unknown')
      this.step(`go ${this.page}`)
    })
  }

  private arm(): void {
    if (this.armed) return
    this.armed = true
    this.timers.setTimeout(() => {
      this.armed = false
      if (this.online) void this.flush()
    }, EVERY)
  }
}

// It has its own fetch: a failure makes no report, and a 401 does not open the pair page.
export const reporter = new Reporter(async (body) => {
  try {
    const res = await fetch('/v1/web-reports', {
      method: 'POST',
      keepalive: true,
      headers: headers({ 'Content-Type': 'application/json' }),
      body,
    })
    return res.status !== 401
  } catch {
    return false
  }
})

// The data of the Runs pages, the badges of the sidebar, and the hooks that read the data.
import { computed, type ReadonlySignal } from '@preact/signals'
import { useEffect, useState } from 'preact/hooks'
import { errorText, get } from '../../api/client'
import { type Resource, resource } from '../../api/resource'
import type { AppCallResult } from '../../api/wire/app-call'
import type { CIRunsPage } from '../../api/wire/ci'
import type { ConductRun } from '../../api/wire/conduct'
import type { VerifyMachines, VerifyRunsPage, VerifySpan } from '../../api/wire/verify-run'
import type { VerifyStats } from '../../api/wire/verify-stats'
import type { Badge } from '../../shell/registry'
import type { LogLine } from '../../ui/log'
import type { SessionRow } from './fix'
import { LogBook } from './lines'
import { LogPoll, type LogSource } from './logPoll'
import { counts, joinRuns, latest, plural } from './model'

const LIMIT = 100

export const verifyRuns = () =>
  resource(
    'runs:verify',
    (signal) => get<VerifyRunsPage>('/v1/verify/runs', { query: { limit: LIMIT }, signal }),
    ['state/verify'],
  )

export const ciRuns = () =>
  resource('runs:ci', (signal) => get<CIRunsPage>('/v1/ci/runs', { query: { limit: LIMIT }, signal }), [
    'state/feed',
    'state/store',
  ])

export const machines = () =>
  resource('runs:machines', (signal) => get<VerifyMachines>('/v1/verify/machines', { signal }), [
    'state/verify',
  ])

export const week = () =>
  resource('runs:week', (signal) => get<VerifyStats>('/v1/verify/stats', { query: { days: 7 }, signal }), [])

export const conductRuns = () =>
  resource('runs:conduct', (signal) => get<ConductRun[]>('/v1/runs', { query: { open: 1 }, signal }), [
    'state/runs',
  ])

export const sessions = () =>
  resource(
    'runs:sessions',
    async (signal) => {
      const answer = await get<AppCallResult>('/v1/actions/session.list', { signal })
      return (answer.data as { sessions?: SessionRow[] } | undefined)?.sessions ?? []
    },
    ['state/sessions', 'state/store'],
  )

export function useData<T>(r: Resource<T>): Resource<T> {
  useEffect(() => r.use(), [r])
  return r
}

export function useRuns() {
  const ci = useData(ciRuns())
  const verify = useData(verifyRuns())
  const items = joinRuns(ci.data.value?.runs ?? [], verify.data.value?.runs ?? [])
  return { ci, verify, items }
}

// The time now, new each second while something moves. A hidden tab stops the clock.
export function useNow(moves: boolean): number {
  const [, setSecond] = useState(0)
  useEffect(() => {
    if (!moves) return
    const timer = setInterval(() => {
      if (!document.hidden) setSecond((n) => n + 1)
    }, 1000)
    return () => clearInterval(timer)
  }, [moves])
  return Date.now()
}

export type RunLog = { lines: LogLine[]; spans: VerifySpan[]; error: string; done: boolean }

const EMPTY: RunLog = { lines: [], spans: [], error: '', done: false }

function source(id: string): LogSource {
  return {
    read: (after, tail, signal) =>
      get(`/v1/verify/runs/${encodeURIComponent(id)}/log`, {
        query: { after: tail === undefined ? after : undefined, tail, wait: '30s' },
        signal,
      }),
    sleep: (ms, signal) =>
      new Promise((done) => {
        const timer = setTimeout(done, ms)
        signal.addEventListener('abort', () => {
          clearTimeout(timer)
          done()
        })
      }),
    now: () => Date.now(),
  }
}

// The log of one run, live. The poll stops when the run changes, when the view goes and when the tab is hidden.
export function useRunLog(id: string | undefined, tail?: number): RunLog {
  const [log, setLog] = useState<RunLog & { id?: string }>(EMPTY)
  useEffect(() => {
    if (!id) return
    const book = new LogBook()
    const spans = new Map<string, VerifySpan>()
    let now: RunLog & { id: string } = { ...EMPTY, id }
    const poll = new LogPoll(
      source(id),
      {
        reply: (r) => {
          for (const s of r.spans ?? []) spans.set(s.name, s)
          const lines = r.data || r.done ? book.add(r.data, r.done) : now.lines
          now = { id, lines, spans: [...spans.values()], error: '', done: r.done }
          setLog(now)
        },
        error: (err) => {
          now = { ...now, error: errorText(err) }
          setLog(now)
        },
      },
      tail,
    )
    const show = () => poll.show(!document.hidden)
    document.addEventListener('visibilitychange', show)
    show()
    return () => {
      document.removeEventListener('visibilitychange', show)
      poll.show(false)
    }
  }, [id, tail])
  return log.id === id ? log : EMPTY
}

// A badge reads its lists only while the sidebar shows it.
function badge(read: () => Badge | undefined): ReadonlySignal<Badge | undefined> {
  let released: Promise<(() => void)[]> | undefined
  return computed(read, {
    watched: () => {
      // A load sets signals, and a computed must not.
      released = Promise.resolve().then(() => [ciRuns().use(), verifyRuns().use()])
    },
    unwatched: () => {
      void released?.then((list) => {
        for (const release of list) release()
      })
    },
  })
}

function shown() {
  return joinRuns(ciRuns().data.value?.runs ?? [], verifyRuns().data.value?.runs ?? [])
}

export const runsBadge = badge(() => {
  const { running } = counts(shown())
  return running ? { count: running, label: `${plural(running, 'run')} now` } : undefined
})

export const failingBadge = badge(() => {
  const n = latest(shown()).filter((i) => i.failed).length
  return n ? { count: n, state: 'fail', label: `${plural(n, 'run')} failed` } : undefined
})

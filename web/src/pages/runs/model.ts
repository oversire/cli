// The runs of CI and of Verify as one list.
import type { CIRunView } from '../../api/wire/ci'
import type { VerifyRun } from '../../api/wire/verify-run'
import type { VerifyStats } from '../../api/wire/verify-stats'
import type { StatusKind } from '../../ui/StatusGlyph'
import { duration } from '../../ui/stripLayout'

export type Mark = { state: StatusKind; word: string }

const VERIFY: Record<VerifyRun['state'], Mark> = {
  queued: { state: 'queue', word: 'Queued' },
  running: { state: 'run', word: 'Runs' },
  passed: { state: 'pass', word: 'Passed' },
  failed: { state: 'fail', word: 'Failed' },
  cancelled: { state: 'stop', word: 'Stopped' },
  timedOut: { state: 'fail', word: 'Timed out' },
  error: { state: 'warn', word: 'Error' },
}

export function verifyMark(run: VerifyRun): Mark {
  return run.state === 'running' && run.stall ? { state: 'you', word: 'No output' } : VERIFY[run.state]
}

const ENDED: Record<string, Mark> = {
  success: { state: 'pass', word: 'Passed' },
  failure: { state: 'fail', word: 'Failed' },
  timed_out: { state: 'fail', word: 'Timed out' },
  startup_failure: { state: 'fail', word: 'Failed' },
  cancelled: { state: 'stop', word: 'Canceled' },
  skipped: { state: 'idle', word: 'Skipped' },
  neutral: { state: 'idle', word: 'Neutral' },
  action_required: { state: 'you', word: 'Needs you' },
}

// The status and the conclusion of a run, a job or a step of GitHub.
export function githubMark(status: string | undefined, conclusion: string | undefined): Mark {
  if (conclusion) return ENDED[conclusion] ?? { state: 'warn', word: conclusion }
  if (status === 'in_progress') return { state: 'run', word: 'Runs' }
  if (status === 'waiting') return { state: 'you', word: 'Waits for approval' }
  return { state: 'queue', word: 'Queued' }
}

export function time(text: string | undefined): number | undefined {
  return text ? Date.parse(text) : undefined
}

// "org/name" gives "name".
export function repoName(repo: string): string {
  return repo.slice(repo.lastIndexOf('/') + 1)
}

export function plural(n: number, one: string, many = `${one}s`): string {
  return `${n} ${n === 1 ? one : many}`
}

export type RunItem = {
  id: string // the row
  to: string // the page of the run
  repo: string
  title: string
  mark: Mark
  at: number // the start, else the time of the request
  ms: number | undefined // none while the run goes on
  item: string | undefined
  work: string // runs with the same value do the same work
  failed: boolean
  active: boolean // it runs or it waits
} & ({ verify: VerifyRun; ci?: undefined } | { ci: CIRunView; verify?: undefined })

export function verifyPath(id: string): string {
  return `run/verify/${encodeURIComponent(id)}`
}

export function ciPath(repo: string, id: string): string {
  return `run/${[...repo.split('/'), id].map(encodeURIComponent).join('/')}`
}

export function verifyItem(run: VerifyRun): RunItem {
  return {
    verify: run,
    id: `v:${run.id}`,
    to: verifyPath(run.id),
    repo: run.repo,
    title: run.command || run.tool,
    mark: verifyMark(run),
    at: time(run.startedAt ?? run.queuedAt) ?? 0,
    ms: run.durationMs,
    item: run.item,
    work: `v:${run.repo}:${run.command}:${run.fromDir ?? run.dir}`,
    failed: run.state === 'failed' || run.state === 'timedOut' || run.state === 'error',
    active: run.state === 'queued' || run.state === 'running',
  }
}

export function ciItem(run: CIRunView): RunItem {
  const repo = run.repo ?? ''
  const name = run.workflow || run.name
  return {
    ci: run,
    id: `c:${repo}:${run.id}`,
    to: ciPath(repo, run.id),
    repo,
    title: run.title ? `${name}: ${run.title}` : name,
    mark: githubMark(run.status, run.conclusion),
    at: time(run.startedAt ?? run.updatedAt) ?? 0,
    ms: run.durationS === undefined || run.status !== 'completed' ? undefined : run.durationS * 1000,
    item: run.item,
    work: `c:${repo}:${name}`,
    failed: run.conclusion === 'failure' && !run.ignored,
    active: run.status !== 'completed',
  }
}

// Newest first.
export function joinRuns(ci: CIRunView[], verify: VerifyRun[]): RunItem[] {
  return [...ci.map(ciItem), ...verify.map(verifyItem)].sort((a, b) => b.at - a.at)
}

// The newest run of each work. The list is newest first.
export function latest(items: RunItem[]): RunItem[] {
  const seen = new Set<string>()
  return items.filter((i) => !seen.has(i.work) && Boolean(seen.add(i.work)))
}

export const TABS = ['all', 'failed', 'linked', 'unlinked'] as const
export type Tab = (typeof TABS)[number]

// An unknown filter shows the live page.
export function tabOf(filter: string | undefined): Tab | 'live' {
  return TABS.find((t) => t === filter) ?? 'live'
}

export type Filter = {
  tab: Tab
  chips: string[] // 'verify', 'github' and names of orgs
  latest: boolean
}

export function orgs(items: RunItem[]): string[] {
  return [
    ...new Set(items.flatMap((i) => (i.repo.includes('/') ? [i.repo.split('/', 1)[0] ?? ''] : []))),
  ].sort()
}

export function filterRuns(items: RunItem[], f: Filter): RunItem[] {
  const sources: string[] = f.chips.filter((c) => c === 'verify' || c === 'github')
  const owners = f.chips.filter((c) => !sources.includes(c))
  const kept = (f.latest ? latest(items) : items).filter(
    (i) =>
      (!sources.length || sources.includes(i.ci ? 'github' : 'verify')) &&
      (!owners.length || owners.some((o) => i.repo.startsWith(`${o}/`))),
  )
  if (f.tab === 'all') return kept
  if (f.tab === 'failed') return kept.filter((i) => i.failed)
  return kept.filter((i) => Boolean(i.item) === (f.tab === 'linked'))
}

export function counts(items: RunItem[]): { running: number; waiting: number } {
  const active = items.filter((i) => i.active)
  const running = active.filter((i) => i.mark.state === 'run' || i.verify?.state === 'running').length
  return { running, waiting: active.length - running }
}

export function liveTitle(items: RunItem[]): string {
  const { running, waiting } = counts(items)
  if (!running && !waiting) return 'No runs now'
  return `${plural(running, 'run')} now, ${waiting} ${waiting === 1 ? 'waits' : 'wait'}`
}

// The one line under the title: a run with no output, else the week.
export function liveAnswer(items: RunItem[], week: VerifyStats | undefined, now: number): string {
  const stalled = items.find((i) => i.verify?.state === 'running' && i.verify.stall)
  const run = stalled?.verify
  if (run?.stall) {
    const quiet = duration(now - Date.parse(run.stall.since))
    return `${run.command} in ${repoName(run.repo)} gives no output for ${quiet}.`
  }
  if (!week) return ''
  if (!week.requests) return 'This week has no Verify run.'
  const wait = duration(week.waits.medianSeconds * 1000)
  return `This week, a run waited ${wait} for a slot, and a saved result answered ${week.cached.toLocaleString('en')} of ${week.requests.toLocaleString('en')} ${week.requests === 1 ? 'request' : 'requests'}.`
}

// The run that the live page shows with no choice in the URL: one with a problem, else the oldest that runs.
export function pickRun(runs: VerifyRun[]): VerifyRun | undefined {
  const oldest = runs
    .filter((r) => r.state === 'running')
    .sort((a, b) => (time(a.startedAt) ?? 0) - (time(b.startedAt) ?? 0))
  return oldest.find((r) => r.stall || r.failedTests?.length) ?? oldest[0] ?? runs[0]
}

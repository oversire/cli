// The pure logic of the pull request pages.
import type { CIRunView, PullRow } from '../../api/wire/ci'
import type { StatusKind } from '../../ui/StatusGlyph'
import { githubMark } from '../runs/model'

export const STATES = ['open', 'merged', 'closed'] as const
export type PullState = (typeof STATES)[number]

export const stateOf = (q: string | null): PullState => STATES.find((s) => s === q) ?? 'open'

export const isOpen = (pr: PullRow): boolean => pr.state === 'OPEN'

export const owner = (pr: PullRow): string => pr.repo.split('/', 1)[0] ?? ''

export const pullPath = (pr: PullRow): string =>
  `pr/${[...pr.repo.split('/'), String(pr.number)].map(encodeURIComponent).join('/')}`

export const size = (pr: PullRow): string =>
  pr.additions || pr.deletions ? `+${pr.additions ?? 0} −${pr.deletions ?? 0}` : ''

export function age(at: string, now: number): string {
  const minutes = Math.max(0, Math.floor((now - Date.parse(at)) / 60_000))
  if (minutes < 60) return `${minutes} min ago`
  if (minutes < 24 * 60) return `${Math.floor(minutes / 60)} h ago`
  return `${Math.floor(minutes / (24 * 60))} d ago`
}

const DECISIONS: Record<string, string> = {
  APPROVED: 'Approved',
  CHANGES_REQUESTED: 'Changes requested',
  REVIEW_REQUIRED: 'Review required',
}

export const decision = (pr: PullRow): string => (pr.draft ? 'Draft' : (DECISIONS[pr.review ?? ''] ?? ''))

// The worst state comes first.
const CHECKS: [StatusKind, string][] = [
  ['fail', 'A check failed'],
  ['you', 'A check needs you'],
  ['warn', 'A check has a warning'],
  ['run', 'Checks run'],
  ['queue', 'Checks wait'],
  ['stop', 'A check was canceled'],
  ['pass', 'Checks passed'],
  ['idle', 'Checks skipped'],
]

export type Checks = {
  runs: CIRunView[] // the latest run of each workflow on the head
  state: StatusKind | undefined // none: the head has no run
  word: string
  failed: CIRunView | undefined
}

// `all` is newest first, as the daemon gives it.
export function checkState(pr: PullRow, all: CIRunView[]): Checks {
  const seen = new Set<string>()
  const runs = all.filter((r) => {
    const name = r.workflow || r.name
    const head = pr.headSha ? r.sha === pr.headSha : r.branch === pr.head
    if (r.repo !== pr.repo || !head || seen.has(name)) return false
    seen.add(name)
    return true
  })
  const states = runs.map((r) => githubMark(r.status, r.conclusion).state)
  const [state, word] = CHECKS.find(([s]) => states.includes(s)) ?? [undefined, 'No checks']
  return { runs, state, word, failed: runs[states.indexOf('fail')] }
}

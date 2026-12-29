// The data of the pull request pages, and the badge of the sidebar.
import { computed } from '@preact/signals'
import { ApiError, get } from '../../api/client'
import { resource } from '../../api/resource'
import type { AppCallResult } from '../../api/wire/app-call'
import type { CIRunsPage, CIRunView, PullRow } from '../../api/wire/ci'
import type { Badge } from '../../shell/registry'
import { plural } from '../runs/model'
import { isOpen, type PullState } from './model'

const LIVE = ['state/feed', 'state/store'] as const

const read = (id: string, args: object, signal: AbortSignal) =>
  get<AppCallResult>(`/v1/actions/${id}`, { query: { args: JSON.stringify(args) }, signal })

// An action answers 200 also when it fails.
function dataOf<T>(answer: AppCallResult): T {
  if (answer.status !== 'ok') throw new ApiError(409, answer.summary, answer)
  return answer.data as T
}

export async function readPulls(signal: AbortSignal, state?: PullState): Promise<PullRow[]> {
  return dataOf<{ prs: PullRow[] }>(await read('pr.list', { limit: 200, ...(state && { state }) }, signal))
    .prs
}

export const pulls = () => resource('pulls:list', readPulls, LIVE)

// null: the daemon does not keep this pull request.
export const pull = (repo: string, number: number) =>
  resource(
    `pulls:one:${repo}#${number}`,
    async (signal) => {
      const answer = await read('pr.get', { repo, number }, signal)
      return answer.status === 'notAllowed' ? null : dataOf<PullRow>(answer)
    },
    LIVE,
  )

// A repo with no CI gives no run.
function none(err: unknown): CIRunView[] {
  if (err instanceof ApiError) return []
  throw err
}

// The CI runs of each query: all of a repo, or those of one head.
export const checkRuns = (queries: Record<string, string>[]) =>
  resource(
    `pulls:checks:${JSON.stringify(queries)}`,
    async (signal) => {
      const lists = queries.map((q) =>
        get<CIRunsPage>('/v1/ci/runs', { query: { limit: 200, ...q }, signal }).then((p) => p.runs, none),
      )
      return (await Promise.all(lists)).flat()
    },
    LIVE,
  )

let released: Promise<() => void> | undefined

// It reads the list only while the sidebar shows it.
export const reviewBadge = computed(
  (): Badge | undefined => {
    const n = (pulls().data.value ?? []).filter((p) => isOpen(p) && !p.mine).length
    return n ? { count: n, label: plural(n, 'review request') } : undefined
  },
  {
    watched: () => {
      // A load sets signals, and a computed must not.
      released = Promise.resolve().then(() => pulls().use())
    },
    unwatched: () => void released?.then((release) => release()),
  },
)

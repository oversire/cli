// The reads and the writes of the item page.
import { ApiError, errorText, get, type Query, send } from '../../api/client'
import { useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { AgentTimePage } from '../../api/wire/agent-span'
import type { DaemonSessionsPage } from '../../api/wire/daemon'
import type { Event, EventPage } from '../../api/wire/event'
import type { ReviewDetail } from '../../api/wire/review'
import type { RunbookRun } from '../../api/wire/runbook'
import type { ItemView } from '../../api/wire/work'
import { navigate } from '../../shell/router'
import { toast } from '../../ui/toast'
import { io } from '../work-kit/ItemMenu'
import { catchUp, itemView, needs, projectList, read, searchTickets, ticketPath } from '../work-kit/reads'
import { write } from '../work-kit/state'

export const itemPath = (key: string, tail = ''): `/v1/${string}` =>
  `/v1/items/${encodeURIComponent(key)}${tail}`

// A deleted ticket takes no write. It can only come back.
export const writable = (item: ItemView): boolean => canWrite.value && !item.deleted

// A tracker that lacks a change does not show its control.
export const canChange = (item: ItemView, change: string): boolean =>
  writable(item) && !!item.can?.includes(change)

// When each item was read: a link of an attachment is signed and gets old.
export const readAt = new Map<string, number>()

export const useItem = (key: string) =>
  useResource(
    `item:${key}`,
    async (signal) => {
      const view = await itemView(key, signal).catch(async (err: unknown) => {
        // The key of an item that waits in the intake opens it there.
        const found = await searchTickets(key, signal).catch(() => undefined)
        const waits = found?.items.find((t) => t.key === key && t.intake)
        if (waits && !signal.aborted) navigate(ticketPath(waits), { replace: true })
        throw err
      })
      readAt.set(key, Date.now())
      return view
    },
    ['state/feed', 'state/store', `item/${key}`],
  )

export const useNeeds = () =>
  useResource('item.needs', needs, [
    'state/sessions',
    'state/reviews',
    'state/runs',
    'state/store',
    'state/feed',
  ])

export const useSessions = () =>
  useResource(
    'item.sessions',
    (signal) => get<DaemonSessionsPage>('/v1/sessions', { query: { schema: 3 }, signal }),
    ['state/sessions'],
  )

// The review of the key, or null when there is none.
export const useReview = (key: string, kind: 'code' | 'plan') =>
  useResource(
    `item.review:${kind}:${key}`,
    async (signal) => {
      try {
        return await get<ReviewDetail>(`/v1/reviews/${encodeURIComponent(key)}`, { query: { kind }, signal })
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return null
        throw err
      }
    },
    ['state/reviews', 'state/group'],
  )

export const useCatchUp = (key: string) =>
  useResource(`item.catchup:${key}`, (signal) => catchUp(key, signal), [
    `item/${key}`,
    'state/sessions',
    'state/store',
    'state/reviews',
  ])

export const useRuns = (key: string) =>
  useResource(
    `item.runs:${key}`,
    (signal) => get<RunbookRun[]>('/v1/runbook-runs', { query: { item: key }, signal }),
    ['state/runs'],
  )

// Reads the pages of a cursor route to its end, at most 20 pages.
export async function pages<P extends { more: boolean; next: number }>(
  path: `/v1/${string}`,
  query: Query,
  signal: AbortSignal,
): Promise<P[]> {
  const out: P[] = []
  let after = 0
  for (let i = 0; i < 20; i++) {
    const page = await get<P>(path, { query: { ...query, after: after || undefined, limit: 1000 }, signal })
    out.push(page)
    if (!page.more) break
    after = page.next
  }
  return out
}

// The event rows of the item and its sub-items.
export const useEvents = (key: string) =>
  useResource(
    `item.events:${key}`,
    async (signal): Promise<Event[]> =>
      (await pages<EventPage>(itemPath(key, '/events'), { tree: 1 }, signal)).flatMap((p) => p.events),
    [`item/${key}`],
  )

export const useTime = (key: string, subs: boolean, agent: string) =>
  useResource(
    `item.time:${key}:${subs}:${agent}`,
    (signal) =>
      get<AgentTimePage>(itemPath(key, '/time'), {
        query: { tree: subs ? 1 : undefined, agent: agent || undefined },
        signal,
      }),
    [`item/${key}`],
  )

export const useProjects = () => useResource('project.list', projectList, ['state/feed'])

export const useAction = <T>(id: string, args: object, on: Parameters<typeof useResource>[2]) =>
  useResource(`${id}:${JSON.stringify(args)}`, (signal) => read<T>(id, args, signal), on)

// Runs an action and shows its answer. True when it ran.
export async function run(id: string, args: object, changed?: () => unknown): Promise<boolean> {
  const r = await write(io, id, args)
  if (!r) return false
  toast({ title: r.summary })
  changed?.()
  return true
}

// Sends a write to a route. A refusal shows its text.
export async function post<T = unknown>(
  path: `/v1/${string}`,
  body?: unknown,
  method: 'POST' | 'PATCH' = 'POST',
): Promise<T | undefined> {
  try {
    return await send<T>(method, path, body)
  } catch (err) {
    toast({ title: errorText(err), state: 'fail' })
    return undefined
  }
}

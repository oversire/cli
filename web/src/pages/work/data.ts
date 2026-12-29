// The reads of the Work page. Each tab and the head share them.
import { ApiError, get } from '../../api/client'
import { useResource } from '../../api/resource'
import type { ItemRow } from '../../api/wire/work'
import type { PaletteItem } from '../../shell/registry'
import { itemList, needs, queue, read } from '../work-kit/reads'
import type { Session } from './model'

const shared = ['state/feed', 'state/sessions', 'state/store'] as const

const WEEK = 7 * 86_400_000

function day(at: Date): string {
  const two = (n: number) => String(n).padStart(2, '0')
  return `${at.getFullYear()}-${two(at.getMonth() + 1)}-${two(at.getDate())}`
}

type Items = { rows: ItemRow[]; open: number; cut: boolean }

// The open items, and the done items of the last 7 days.
async function items(mine: boolean, signal: AbortSignal): Promise<Items> {
  const args = { limit: 1000, ...(mine && { assignee: 'me' }) }
  const since = day(new Date(Date.now() - WEEK))
  const [open, done] = await Promise.all([
    itemList({ ...args, group: 'todo,progress,review,blocked' }, signal),
    itemList({ ...args, group: 'done', updatedSince: since }, signal),
  ])
  return { rows: [...open.items, ...done.items], open: open.total, cut: Boolean(open.cut || done.cut) }
}

export const useItems = (mine: boolean) =>
  useResource(`work.items:${mine}`, (signal) => items(mine, signal), shared)

export const useNeeds = () => useResource('needs', needs, shared)

export const useQueue = () => useResource('work.queue', queue, shared)

export const useSessions = () =>
  useResource(
    'work.sessions',
    async (signal) => (await read<{ sessions: Session[] }>('session.list', {}, signal)).sessions,
    ['state/sessions', 'kind/session.*', 'kind/wait.*'],
  )

// The worktrees that wait for a cleanup. One read for each visit.
export const useCleanup = () =>
  useResource(
    'work.lines',
    (signal) => read<{ items?: Record<string, unknown> }>('worktree.lines', {}, signal),
    [],
  )

export const usePlans = () =>
  useResource(
    'work.plans',
    async (signal) => {
      const page = await get<{ reviews: { key: string; kind: string; state: string }[] }>('/v1/reviews', {
        query: { all: 1 },
        signal,
      })
      return new Set(page.reviews.filter((r) => r.kind === 'plan' && r.state === 'ready').map((r) => r.key))
    },
    ['state/reviews'],
  )

type Hit = { key: string; title: string; status?: string; project?: string; intake?: string }

// The tickets and the intake items of the palette. The daemon reads only its own data.
export async function findTickets(query: string, signal: AbortSignal): Promise<PaletteItem[]> {
  const found = await read<{ items: Hit[]; slow?: { group: string }[] }>(
    'search.all',
    { query, loaded: true, limit: 25 },
    signal,
  )
  if (found.slow?.some((s) => s.group === 'items')) throw new ApiError(0, 'The search of the items failed.')
  return found.items.map((i) => {
    const path = i.intake ? ['intake', i.project ?? '', i.intake] : ['item', i.key]
    return {
      id: i.intake ?? i.key,
      title: i.title,
      icon: i.intake ? 'intake' : 'work',
      to: path.map(encodeURIComponent).join('/'),
      ...(i.key && { key: i.key }),
      ...(i.status && { state: i.status }),
    }
  })
}

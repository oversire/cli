// The reads of the Work page. Each tab and the head share them.
import { ApiError, get } from '../../api/client'
import { useResource } from '../../api/resource'
import type { PaletteItem } from '../../shell/registry'
import { needs, queue, read, searchTickets, ticketPath } from '../work-kit/reads'

const shared = ['state/feed', 'state/sessions', 'state/store'] as const

export const useNeeds = () => useResource('needs', needs, shared)

export const useQueue = () => useResource('work.queue', queue, shared)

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

// The tickets and the intake items of the palette.
export async function findTickets(query: string, signal: AbortSignal): Promise<PaletteItem[]> {
  const found = await searchTickets(query, signal)
  if (found.slow?.some((s) => s.group === 'items')) throw new ApiError(0, 'The search of the items failed.')
  return found.items.map((i) => ({
    id: i.intake ?? i.key,
    title: i.title,
    icon: i.intake ? 'intake' : 'work',
    to: ticketPath(i),
    ...(i.key && { key: i.key }),
    ...(i.status && { state: i.status }),
  }))
}

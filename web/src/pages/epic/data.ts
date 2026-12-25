// The reads of the epic page. Each key starts with "epic-", apart from the keys of other pages.
import { get } from '../../api/client'
import { useResource } from '../../api/resource'
import type { AgentTimePage } from '../../api/wire/agent-span'
import type { Event, EventPage } from '../../api/wire/event'
import type { TokenUsagePage } from '../../api/wire/token-usage'
import type { EpicView } from '../../api/wire/work'
import { epicView } from '../work-kit/reads'

export const useEpic = ({ project = '', id = '' }: Record<string, string>) =>
  useResource(`epic-show:${project}/${id}`, (signal) => epicView(id, project, signal), [
    'state/feed',
    'state/store',
  ])

const MAX_ITEMS = 80 // as the app
const BATCH = 8
const itemTopic = (key: string) => `item/${key}` as const

// The rows of the epic, its members and their sub-items. The daemon has no one read for them.
async function events(keys: string[], signal: AbortSignal): Promise<Event[]> {
  const rows = new Map<number, Event>()
  for (let i = 0; i < keys.length; i += BATCH) {
    const pages = await Promise.all(
      keys.slice(i, i + BATCH).map((key) =>
        get<EventPage>(`/v1/items/${encodeURIComponent(key)}/events`, {
          query: { tree: 1, limit: 1000 },
          signal,
        }),
      ),
    )
    for (const page of pages) for (const row of page.events) rows.set(row.seq, row)
  }
  return [...rows.values()].sort((a, b) => a.at.localeCompare(b.at) || a.seq - b.seq)
}

export function useEvents(view: EpicView) {
  const keys = [view.eventKey, ...view.members.map((m) => m.key).slice(0, MAX_ITEMS)]
  return useResource(`epic-events:${keys.join()}`, (signal) => events(keys, signal), keys.map(itemTopic))
}

export function useUsage(view: EpicView) {
  // With no start date, one year: the default of the daemon is 30 days.
  const since = view.startDate ?? new Date(Date.now() - 365 * 86_400_000).toISOString().slice(0, 10)
  return useResource(
    `epic-usage:${view.eventKey}:${since}`,
    (signal) =>
      get<TokenUsagePage>('/v1/usage', {
        query: { epic: view.eventKey, by: 'item', cost: 1, since },
        signal,
      }),
    ['state/sessions'],
  )
}

export function useTime(view: EpicView) {
  const keys = [view.eventKey, ...view.members.map((m) => m.key).slice(0, MAX_ITEMS)]
  return useResource(
    `epic-time:${keys.join()}`,
    (signal) =>
      get<AgentTimePage>(`/v1/items/${encodeURIComponent(view.eventKey)}/time`, {
        query: { tree: 1 },
        signal,
      }),
    keys.map(itemTopic),
  )
}

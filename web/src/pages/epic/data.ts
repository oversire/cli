// The reads of the epic page. Each key starts with "epic-", apart from the keys of other pages.
import { get } from '../../api/client'
import type { Topic } from '../../api/live'
import { useResource } from '../../api/resource'
import type { AgentTimePage } from '../../api/wire/agent-span'
import type { Event, EventPage } from '../../api/wire/event'
import type { TokenUsagePage } from '../../api/wire/token-usage'
import type { EpicView } from '../../api/wire/work'

const zone = () => Intl.DateTimeFormat().resolvedOptions().timeZone

// A page can watch 200 topics. A larger epic watches its project.
function topics(view: EpicView): Topic[] {
  if (view.members.length > 199) return [`project/${view.project}`]
  return [view.eventKey, ...view.members.map((m) => m.key)].map((key) => `item/${key}` as const)
}

const memberKeys = (view: EpicView) => view.members.map((m) => m.key).join()

// The load of the event rows of an epic and of its items, in seq order. A later load reads only the new
// rows, and it gives the same array when there are none.
export function eventLoader(epicKey: string, kinds: string, read: typeof get) {
  let rows: Event[] = []
  return async (signal: AbortSignal): Promise<Event[]> => {
    const found: Event[] = []
    let after = rows.at(-1)?.seq
    for (let more = true; more; ) {
      const page = await read<EventPage>(`/v1/items/${encodeURIComponent(epicKey)}/events`, {
        query: { tree: 1, limit: 1000, kinds, after },
        signal,
      })
      found.push(...page.events)
      after = page.next
      more = page.more
    }
    if (found.length) rows = [...rows, ...found]
    return rows
  }
}

export function useEvents(view: EpicView, kinds: string) {
  return useResource(
    `epic-events:${view.eventKey}:${kinds}:${memberKeys(view)}`,
    eventLoader(view.eventKey, kinds, get),
    topics(view),
  )
}

export function useUsage(view: EpicView, by: 'model' | 'day,phase' | 'item,phase' | 'scope') {
  // With no start date, one year: the default of the daemon is 30 days.
  const since = view.startDate ?? new Date(Date.now() - 365 * 86_400_000).toISOString().slice(0, 10)
  return useResource(
    `epic-usage:${view.eventKey}:${since}:${by}`,
    (signal) =>
      get<TokenUsagePage>('/v1/usage', {
        query: { epic: view.eventKey, by, cost: 'list', limit: 1000, tz: zone(), since },
        signal,
      }),
    ['kind/turn.ended', 'kind/epic.*'],
  )
}

export function useTime(view: EpicView) {
  return useResource(
    `epic-time:${view.eventKey}:${memberKeys(view)}`,
    (signal) =>
      get<AgentTimePage>(`/v1/items/${encodeURIComponent(view.eventKey)}/time`, {
        query: { tree: 1, wall: 1 },
        signal,
      }),
    topics(view),
  )
}

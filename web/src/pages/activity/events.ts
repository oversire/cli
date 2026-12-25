// The domains, the lines and the targets of the event rows.
import type { Event, EventPage } from '../../api/wire/event'
import type { IconName } from '../../ui/Icon'

type Domain = { id: string; label: string; icon: IconName; kinds: string[] }

// The last domain takes each kind that no other domain takes. `kinds` is also the filter of the daemon.
const OVERSIRE: Domain = {
  id: 'oversire',
  label: 'OverSire',
  icon: 'gear',
  kinds: [
    'account.*',
    'agent.*',
    'alert.*',
    'app.*',
    'arbor.*',
    'artifact.*',
    'automation.*',
    'autopilot.*',
    'backup.*',
    'daemon.*',
    'device.*',
    'group.*',
    'hooks.*',
    'job.*',
    'limits.*',
    'link.*',
    'pace.*',
    'plan.*',
    'price.*',
    'project.*',
    'queue.*',
    'secret.*',
    'settings.*',
    'snap.*',
    'vendor.*',
  ],
}

export const DOMAINS: Domain[] = [
  { id: 'items', label: 'Items', icon: 'work', kinds: ['item.*', 'epic.*'] },
  {
    id: 'comments',
    label: 'Comments',
    icon: 'note',
    kinds: ['comment.*', 'artifact.commented', 'artifact.comment.*', 'artifact.feedback.*'],
  },
  { id: 'git', label: 'Git and PRs', icon: 'branch', kinds: ['git.*', 'worktree.*', 'pr.*', 'release.*'] },
  { id: 'ci', label: 'CI', icon: 'runs', kinds: ['ci.*', 'verify.*'] },
  {
    id: 'agents',
    label: 'Agents',
    icon: 'term',
    kinds: [
      'session.*',
      'turn.*',
      'wait.*',
      'worker.*',
      'subagent.*',
      'context.*',
      'conduct.*',
      'runbook.*',
      'prompt.*',
      'question.*',
      'approval.*',
      'keepgoing.*',
      'groom.*',
      'sweep.*',
    ],
  },
  { id: 'reviews', label: 'Reviews', icon: 'eye', kinds: ['review.*'] },
  { id: 'intake', label: 'Intake', icon: 'intake', kinds: ['intake.*'] },
  OVERSIRE,
]

const takes = (pattern: string, kind: string) =>
  pattern.endsWith('.*') ? kind.startsWith(pattern.slice(0, -1)) : kind === pattern

export const domainOf = (kind: string): Domain =>
  DOMAINS.find((d) => d.kinds.some((p) => takes(p, kind))) ?? OVERSIRE

export type Feed = { events: Event[]; more: boolean }

// Adds a page of the newest rows. A page that does not reach the old rows takes their place.
export function addNewest(feed: Feed | undefined, page: EventPage): Feed {
  const top = feed?.events[0]?.seq
  const last = page.events.at(-1)?.seq ?? 0
  if (!feed || top === undefined || (page.more && last > top)) return { events: page.events, more: page.more }
  return { events: [...page.events.filter((e) => e.seq > top), ...feed.events], more: feed.more }
}

// count is more than 1 for the rows of one item and one day.
export type Line = { id: string; event: Event; count: number }
type Day = { day: string; lines: Line[] }

const dayOf = (at: Date) => `${at.getFullYear()}-${at.getMonth() + 1}-${at.getDate()}`

// The rows of each day, newest first. The `item.*` rows of one item make one line.
export function days(events: Event[]): Day[] {
  const out = new Map<string, Map<string, Line>>()
  for (const event of [...events].sort((a, b) => b.at.localeCompare(a.at) || b.seq - a.seq)) {
    const day = dayOf(new Date(event.at))
    const id = event.item && event.kind.startsWith('item.') ? `item:${event.item}` : event.id
    const lines = out.get(day) ?? new Map<string, Line>()
    out.set(day, lines)
    const line = lines.get(id)
    if (line) line.count++
    else lines.set(id, { id: `${day}:${id}`, event, count: 1 })
  }
  return [...out].map(([day, lines]) => ({ day, lines: [...lines.values()] }))
}

export function dayTitle(day: string, now: Date): string {
  const [y, m, d] = day.split('-').map(Number) as [number, number, number]
  const date = new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'long' }).format(
    new Date(y, m - 1, d),
  )
  if (day === dayOf(now)) return `Today, ${date}`
  if (day === dayOf(new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1)))
    return `Yesterday, ${date}`
  return date
}

// Where a row goes: a page of a vendor, or a page of the app. A run and a pull request are vendor pages.
export function target(e: Event): { to?: string; url?: string } {
  const link = e.payload?.url
  const url = typeof link === 'string' && /^https?:\/\//.test(link) ? link : undefined
  if (url && /^(ci|pr|release)\./.test(e.kind)) return { url }
  if (e.item) return { to: `item/${e.item}` }
  const id = e.payload?.id
  if (e.kind.startsWith('artifact.') && typeof id === 'string')
    return { to: `artifacts?id=${encodeURIComponent(id)}` }
  return url ? { url } : {}
}

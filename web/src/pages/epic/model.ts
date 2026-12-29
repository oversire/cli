// The pure parts of the epic page.
import type { PullRow } from '../../api/wire/ci'
import type { Event } from '../../api/wire/event'
import type { ReviewSummary } from '../../api/wire/review'
import type { EpicMember, EpicView, ItemRow } from '../../api/wire/work'
import type { StatusKind } from '../../ui/StatusGlyph'

export const day = (iso: string): string =>
  new Date(iso.length === 10 ? `${iso}T00:00:00` : iso).toLocaleDateString('en-GB', {
    day: 'numeric',
    month: 'short',
  })

export const clock = (iso: string): string =>
  new Date(iso).toLocaleTimeString('en-GB', { hour: '2-digit', minute: '2-digit' })

type Ends = Pick<EpicView, 'state' | 'forecast' | 'targetDate' | 'lateDays'>

export function endText(v: Ends): string {
  if (v.state === 'done') return 'Done.'
  if (!v.forecast.end) return v.targetDate ? `Due ${day(v.targetDate)}.` : 'No end date.'
  const late = v.lateDays ?? v.forecast.lateBy ?? 0
  const text = `Ends about ${day(v.forecast.end)}`
  return late > 0 ? `${text}, ${late} ${late === 1 ? 'day' : 'days'} late.` : `${text}.`
}

const GLYPHS: Record<string, StatusKind> = {
  done: 'pass',
  working: 'run',
  input: 'you',
  waits: 'wait',
  nospec: 'plan',
  ready: 'queue',
}

export const memberGlyph = (state = ''): StatusKind => GLYPHS[state] ?? 'idle'

export const nowMembers = (members: EpicMember[]): EpicMember[] =>
  members.filter((m) => m.state === 'working' || m.state === 'input')

export type BurnPoint = { at: number; scope: number; done: number }

type Burn = { total: number; done: number; start?: string; ended: boolean; now: number }

const CLOSED = new Set(['completed', 'cancelled', 'canceled', 'done'])

// The members and the done members at each minute, from the event rows. The last point is the rollup.
export function burnup(rows: Event[], epicKey: string, o: Burn): BurnPoint[] {
  const members = new Set<string>()
  const closed = new Set<string>()
  const points: BurnPoint[] = []
  const sorted = [...rows].sort((a, b) => a.at.localeCompare(b.at))
  for (const row of sorted) {
    if (!apply(row, epicKey, members, closed)) continue
    const at = Math.floor(Date.parse(row.at) / 60_000) * 60_000
    push(points, { at, scope: members.size, done: [...members].filter((k) => closed.has(k)).length })
  }
  const first = sorted[0]
  const last = sorted[sorted.length - 1]
  const end = o.ended && last ? Date.parse(last.at) : o.now
  const start = Math.min(
    first ? Date.parse(first.at) : end,
    o.start ? Date.parse(o.start) : end,
    end - 3_600_000,
  )
  return [
    { at: start, scope: 0, done: 0 },
    ...points,
    { at: end, scope: o.total, done: Math.min(o.done, o.total) },
  ]
}

function apply(row: Event, epicKey: string, members: Set<string>, closed: Set<string>): boolean {
  const item = row.item
  if (!item) return false
  if (row.kind === 'item.state_changed') {
    if (CLOSED.has(String(row.payload?.group))) closed.add(item)
    else closed.delete(item)
    return members.has(item)
  }
  if (row.parentItem !== epicKey) return false
  if (row.kind === 'epic.item_added') members.add(item)
  else if (row.kind === 'epic.item_removed') members.delete(item)
  else return false
  return true
}

function push(points: BurnPoint[], p: BurnPoint): void {
  const last = points[points.length - 1]
  if (last?.at === p.at) points.pop()
  const before = points[points.length - 1]
  if (before ? before.scope === p.scope && before.done === p.done : p.scope === 0) return
  points.push(p)
}

// The points of a step line in a box of the width and height.
export function stepLine(points: BurnPoint[], of: 'scope' | 'done', width: number, height: number): string {
  const first = points[0]
  const last = points[points.length - 1]
  if (!first || !last) return ''
  const top = Math.max(1, ...points.map((p) => p.scope))
  const x = (at: number) => Math.round(((at - first.at) / Math.max(1, last.at - first.at)) * width)
  const y = (n: number) => Math.round(height - (n / top) * height)
  const out: string[] = []
  let before = first
  for (const p of points) {
    out.push(`${x(p.at)},${y(before[of])}`, `${x(p.at)},${y(p[of])}`)
    before = p
  }
  return out.join(' ')
}

export type Change = {
  key: string
  title: string
  review?: ReviewSummary
  pulls: PullRow[]
  approved: boolean // a fresh approval
  merged: boolean
}

function change(m: EpicMember, review: ReviewSummary | undefined, pulls: PullRow[]): Change {
  const all = (test: (p: PullRow) => boolean) => pulls.length > 0 && pulls.every(test)
  return {
    key: m.key,
    title: m.title,
    ...(review && { review }),
    pulls,
    approved: review
      ? Boolean(review.approval && !review.approval.stale)
      : all((p) => p.review?.toUpperCase() === 'APPROVED'),
    merged: review ? review.state === 'merged' : all((p) => p.state.toLowerCase() === 'merged'),
  }
}

// The members that have a review or a pull request. An approved one that is not merged shows only with showApproved.
export function changes(
  members: EpicMember[],
  reviews: ReviewSummary[],
  pulls: PullRow[],
  showApproved: boolean,
): Change[] {
  return members
    .map((m) =>
      change(
        m,
        reviews.find((r) => r.key === m.key && r.kind === 'code'),
        pulls.filter((p) => p.item === m.key),
      ),
    )
    .filter((c) => (c.review || c.pulls.length > 0) && (showApproved || c.merged || !c.approved))
}

export type ChangeRow = Change & {
  state: string
  repos: string[]
  commits?: number
  added?: number
  removed?: number
  mergedAt?: string
}

const sum = (list: (number | undefined)[]): number | undefined =>
  list.some((n) => n !== undefined) ? list.reduce<number>((all, n) => all + (n ?? 0), 0) : undefined

// The facts of a change, from its review or else from its pull requests.
export function changeRow(c: Change): ChangeRow {
  const { review, pulls } = c
  const open = pulls.some((p) => p.state.toLowerCase() === 'open')
  const landed = review?.landed ?? []
  const repos = review?.repos ?? []
  const names = review
    ? [...repos, ...landed].map((r) => r.name)
    : pulls.map((p) => p.repo.split('/').pop() ?? '')
  const lines = review ? repos : pulls.map((p) => ({ added: p.additions, removed: p.deletions }))
  // A merged review has the commits that landed. An open one has the commits ahead of its base.
  const commits = c.merged ? landed.map((r) => r.commits) : repos.map((r) => r.ahead)
  const facts = {
    commits: sum(commits),
    added: sum(lines.map((r) => r.added)),
    removed: sum(lines.map((r) => r.removed)),
    mergedAt: review?.mergedAt,
  }
  return {
    ...c,
    state: c.merged ? 'merged' : c.approved ? 'approved' : (review?.state ?? (open ? 'open' : 'closed')),
    repos: [...new Set(names)],
    // No key for an unknown fact.
    ...(Object.fromEntries(Object.entries(facts).filter(([, v]) => v !== undefined)) as Pick<
      ChangeRow,
      keyof typeof facts
    >),
  }
}

export type MemberRow = EpicMember & { item?: ItemRow; group: string; links: number }

// group is the state group of the filter. Backlog and Canceled come from the name of the status.
export function memberRow(m: EpicMember, item: ItemRow | undefined): MemberRow {
  const status = (item?.status ?? m.status ?? '').toLowerCase()
  const fallback =
    m.state === 'done' ? 'done' : m.state === 'working' || m.state === 'input' ? 'progress' : 'todo'
  const named = status.includes('cancel') ? 'canceled' : status.includes('backlog') ? 'backlog' : undefined
  return {
    ...m,
    ...(item && { item }),
    group: named ?? item?.group ?? fallback,
    links: (item?.blockedBy?.length ?? 0) + (item?.blocks?.length ?? 0),
  }
}

// "< 1 s", "41 s", "8 min", "3 h", "147 h 17 min".
export function duration(ms: number): string {
  if (ms < 1000) return '< 1 s'
  const seconds = Math.round(ms / 1000)
  if (seconds < 60) return `${seconds} s`
  const minutes = Math.round(ms / 60_000)
  const hours = Math.floor(minutes / 60)
  if (!hours) return `${minutes} min`
  return minutes % 60 ? `${hours} h ${minutes % 60} min` : `${hours} h`
}

// "842", "6K", "2.3M", "574M", "3.40B".
export function count(n: number): string {
  if (n < 1000) return String(Math.round(n))
  if (n < 999_500) return `${Math.round(n / 1000)}K`
  if (n < 999_500_000) return `${(n / 1e6).toFixed(n < 99_950_000 ? 1 : 0)}M`
  return `${(n / 1e9).toFixed(2)}B`
}

// "$918", "$1.23", "2¢", "$0".
export function money(usd: number): string {
  if (usd >= 10) return `$${Math.round(usd).toLocaleString('en-US')}`
  if (usd >= 1) return `$${usd.toFixed(2)}`
  return usd > 0 ? `${Math.max(1, Math.round(usd * 100))}¢` : '$0'
}

// The sort, the groups and the filters of item rows.
import type { ItemRow } from '../../api/wire/work'
import type { StatusKind } from '../../ui/StatusGlyph'

// What the daemon knows of the keys, apart from the tracker.
export type Marks = {
  needs: ReadonlySet<string> // wait for the user
  urgent: ReadonlySet<string> // stuck, or with a failed CI run
  working: ReadonlySet<string>
  queued: ReadonlySet<string>
  cleanup: ReadonlySet<string>
}

export type Group = { id: string; title: string; rows: ItemRow[] }

const STATES = [
  ['favorites', 'Favorites'],
  ['needs', 'Needs you'],
  ['progress', 'In progress'],
  ['ready', 'Ready'],
  ['backlog', 'Backlog'],
  ['done', 'Done today'],
] as const
type State = (typeof STATES)[number][0]

const PRIORITIES = ['urgent', 'high', 'medium', 'low']

function priorityRank(priority = ''): number {
  const n = PRIORITIES.indexOf(priority.toLowerCase())
  return n < 0 ? PRIORITIES.length : n
}

// Priority first, then the newest change.
function byPriority(a: ItemRow, b: ItemRow): number {
  return (
    priorityRank(a.priority) - priorityRank(b.priority) ||
    b.updatedAt.localeCompare(a.updatedAt) ||
    a.key.localeCompare(b.key, undefined, { numeric: true })
  )
}

function stateOf(r: ItemRow, marks: Marks): State {
  if (marks.needs.has(r.key)) return 'needs'
  if (r.group === 'done') return 'done'
  if (r.group !== 'todo') return 'progress'
  return r.status?.toLowerCase() === 'backlog' ? 'backlog' : 'ready'
}

// Stuck, failed and working items come first in In progress.
function inState(marks: Marks, state: State) {
  const first = (r: ItemRow) => Number(marks.urgent.has(r.key) || marks.working.has(r.key))
  return (a: ItemRow, b: ItemRow) => (state === 'progress' ? first(b) - first(a) : 0) || byPriority(a, b)
}

export type GroupOptions = { by: 'state' | 'project'; marks: Marks; now: Date; allDone: boolean }

// Groups the rows of the work list. A done item shows for one day, or for 7 days with allDone.
export function groupWork(rows: ItemRow[], o: GroupOptions): Group[] {
  const since = new Date(o.now.getFullYear(), o.now.getMonth(), o.now.getDate() - (o.allDone ? 7 : 0))
  const shown = rows.filter((r) => r.group !== 'done' || new Date(r.updatedAt) >= since)
  const groups = o.by === 'state' ? stateGroups(shown, o) : projectGroups(shown, o.marks)
  return groups.filter((g) => g.rows.length > 0)
}

// Each item is in one group: the first that takes it.
function stateGroups(rows: ItemRow[], o: GroupOptions): Group[] {
  const of = (r: ItemRow): State => (r.favorite ? 'favorites' : stateOf(r, o.marks))
  return STATES.map(([id, title]) => ({
    id,
    title: id === 'done' && o.allDone ? 'Done, last 7 days' : title,
    rows: rows.filter((r) => of(r) === id).sort(inState(o.marks, id)),
  }))
}

function projectGroups(rows: ItemRow[], marks: Marks): Group[] {
  const rank = (r: ItemRow) => STATES.findIndex(([id]) => id === stateOf(r, marks))
  return [...new Set(rows.map((r) => r.project))].sort().map((project) => ({
    id: project,
    title: project,
    rows: rows.filter((r) => r.project === project).sort((a, b) => rank(a) - rank(b) || byPriority(a, b)),
  }))
}

// Keeps the rows of a project, and the rows where the key, the title or a label has the text.
export function filterRows(rows: ItemRow[], f: { text?: string; project?: string }): ItemRow[] {
  const text = f.text?.trim().toLowerCase() ?? ''
  return rows.filter(
    (r) =>
      (!f.project || r.project === f.project) &&
      (!text || [r.key, r.title, ...r.labels].some((s) => s.toLowerCase().includes(text))),
  )
}

export function rowState(r: ItemRow, marks: Marks): StatusKind {
  if (marks.needs.has(r.key)) return 'you'
  if (marks.working.has(r.key)) return 'run'
  if (r.group === 'done') return 'pass'
  if (r.group === 'blocked') return 'warn'
  if (marks.queued.has(r.key)) return 'queue'
  if (r.group === 'review') return 'wait'
  return r.group === 'progress' ? 'plan' : 'idle'
}

// The words at the end of a row.
export function rowNotes(r: ItemRow, marks: Marks): string[] {
  const done = r.subDone ?? 0
  const total = r.subTotal ?? 0
  const notes = total ? [`${done} of ${total}`] : []
  if (marks.queued.has(r.key)) notes.push('Queued')
  if (r.group === 'done' && total > done) notes.push(`Done, ${total - done} open`)
  if (r.group === 'done' && marks.cleanup.has(r.key)) notes.push('Done, cleanup')
  return notes
}

export function age(at: string, now: Date): string {
  const minutes = Math.max(0, Math.floor((now.getTime() - new Date(at).getTime()) / 60_000))
  if (minutes < 60) return `${minutes}m`
  if (minutes < 24 * 60) return `${Math.floor(minutes / 60)}h`
  const days = Math.floor(minutes / (24 * 60))
  return days < 14 ? `${days}d` : `${Math.floor(days / 7)}w`
}

export function duration(ms: number): string {
  const min = Math.round(ms / 60_000)
  if (min < 1) return ms > 0 ? `${Math.max(1, Math.round(ms / 1000))} s` : '0 min'
  if (min < 60) return `${min} min`
  return `${Math.floor(min / 60)} h ${min % 60} min`
}

export const dayTime = (at: string | number): string =>
  new Date(at).toLocaleString(undefined, {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  })

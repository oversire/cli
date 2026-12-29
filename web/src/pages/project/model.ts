// The pure parts of the project page.
import type { ProjectLooks } from '../../api/wire/project-look'
import type { ItemRow, ProjectRow } from '../../api/wire/work'
import { filterRows } from '../work-kit/item'

export const day = (iso: string): string =>
  new Date(iso.length === 10 ? `${iso}T00:00:00` : iso).toLocaleDateString('en-GB', {
    day: 'numeric',
    month: 'short',
  })

type Ends = { end?: string | undefined; critical?: string[] | undefined }

// The line below the name of a project. A part with no value is out. `open` is undefined while nothing is loaded.
export function headLine(open: number | undefined, plan: Ends | undefined): string {
  if (open === undefined) return ''
  const critical = plan?.critical?.length
  return [
    `${open} open ${open === 1 ? 'item' : 'items'}`,
    open > 0 && plan?.end && `Ends ${day(plan.end)}`,
    critical && `${critical} on the critical path`,
  ]
    .filter(Boolean)
    .join(' · ')
}

export const SHOW = [
  { value: 'mine', label: 'Mine' },
  { value: 'session', label: 'Has session' },
  { value: 'ci', label: 'Failing' },
  { value: 'sub', label: 'Sub-items' },
  { value: 'done', label: 'Show done' },
]

export type Facts = {
  me: string
  sessions: ReadonlySet<string>
  failing: ReadonlySet<string>
  text?: string
}

// A list in the query of the URL, for example "mine,done".
export const words = (value: string | null): string[] => (value ? value.split(',') : [])

// The rows of the list. Sub-items show only when the user asks for them, done items also with a text.
export function listRows(rows: ItemRow[], show: string[], f: Facts): ItemRow[] {
  const on = new Set(show)
  const done = on.has('done') || Boolean(f.text?.trim())
  return filterRows(rows, f).filter(
    (r) =>
      (on.has('sub') || !r.parent) &&
      (done || r.group !== 'done') &&
      (!on.has('mine') || r.assignees.includes(f.me)) &&
      (!on.has('session') || f.sessions.has(r.key)) &&
      (!on.has('ci') || f.failing.has(r.key)),
  )
}

export type State = { id: string; name: string }
export type Group = { id: string; title: string; rows: ItemRow[] }

// One group for each state, in the order of the tracker. A state with no row stays: it is a board column.
export const columns = (states: State[], rows: ItemRow[]): Group[] =>
  states.map((s) => ({ id: s.id, title: s.name, rows: rows.filter((r) => r.statusId === s.id) }))

// The groups of the list. A group with no row does not show.
export function groups(rows: ItemRow[], states: State[], epics?: State[]): Group[] {
  if (!epics) return columns(states, rows).filter((g) => g.rows.length > 0)
  const known = new Set(epics.map((e) => e.id))
  return [
    ...epics.map((e) => ({ id: e.id, title: e.name, rows: rows.filter((r) => r.epic === e.id) })),
    { id: 'none', title: 'No epic', rows: rows.filter((r) => !r.epic || !known.has(r.epic)) },
  ].filter((g) => g.rows.length > 0)
}

// The state at the left (-1) or at the right (1) of a state on the board.
export function neighbor(states: State[], id: string | undefined, step: -1 | 1): State | undefined {
  const at = states.findIndex((s) => s.id === id)
  return at < 0 ? undefined : states[at + step]
}

// The projects of the sidebar: not hidden, the favorites first, and each group in order of name.
export function byFavorite(projects: ProjectRow[], looks: ProjectLooks): ProjectRow[] {
  const rank = (p: ProjectRow) => (looks[p.identifier]?.favorite ? 0 : 1)
  return projects
    .filter((p) => !looks[p.identifier]?.hidden)
    .sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name))
}

// The entry "Only this project" keeps a page that has a project filter.
export function onlyProject(path: string, key: string): string {
  const keeps = ['activity', 'work', 'work/items', 'work/epics']
  return `${keeps.includes(path) ? path : 'work/items'}?project=${key}`
}

// The new address of the old tab "list", below the project. It keeps the query.
export function openTab(tab: string, query: URLSearchParams): string | undefined {
  if (tab !== 'list') return
  return query.size ? `items?${query}` : 'items'
}

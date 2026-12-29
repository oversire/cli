import type { ArtifactRow, ArtifactSessionLink } from '../../api/wire/artifact'
import type { IconName } from '../../ui/Icon'
import type { StatusKind } from '../../ui/StatusGlyph'
import type { Sort } from '../../ui/Table'

export type Mark = { state: StatusKind; text: string }

const KINDS: Record<string, { icon: IconName; word: string }> = {
  html: { icon: 'eye', word: 'HTML' },
  react: { icon: 'term', word: 'React' },
  doc: { icon: 'note', word: 'Doc' },
  canvas: { icon: 'art', word: 'Canvas' },
  'design-system': { icon: 'star', word: 'Design system' },
  report: { icon: 'stats', word: 'Report' },
}

export const kindOf = (kind: string) => KINDS[kind] ?? { icon: 'art' as const, word: kind }

export function targetTitle(target: string): string {
  if (target === 'mac') return 'This Mac'
  return target.startsWith('claude:') ? `Claude · ${target.slice('claude:'.length)}` : target
}

// The state of the copy on the target. The first rule that matches wins.
export function copyMark(row: ArtifactRow): Mark {
  const c = row.copy
  if (!c) return { state: 'queue', text: 'No version yet' }
  const unchecked = c.unchecked ? ' · account not checked' : ''
  const mark = (state: StatusKind, ...parts: (string | undefined)[]): Mark => ({
    state,
    text: parts.filter(Boolean).join(' · ') + unchecked,
  })
  const v = `v${c.version}`
  if (c.state === 'refused') return mark('stop', 'Not published', c.reason)
  if (c.state === 'failed') return mark('fail', 'Failed', c.reason)
  if (c.state === 'waiting') return mark('wait', `Waiting for ${targetTitle(row.target)}`, v, c.reason)
  if (c.private) return mark('you', 'Private', 'share in claude.ai', v)
  if (c.static) return mark('pass', 'Static copy', v, 'the charts do not update on Claude')
  return mark('pass', 'Published', v, row.target.startsWith('claude:') ? 'shared with the org' : undefined)
}

export function sessionMark(link: ArtifactSessionLink): Mark {
  const name = [link.session?.harness, link.session?.title && `“${link.session.title}”`]
  const mark = (state: StatusKind, ...parts: (string | undefined)[]): Mark => ({
    state,
    text: parts.filter(Boolean).join(' · '),
  })
  if (link.state === 'live') return mark('pass', 'Linked', ...name, 'live')
  if (link.state === 'queued') return mark('wait', 'Linked', ...name, 'queued')
  if (link.state === 'broken') return mark('fail', 'Link broken', ...name)
  if (link.state === 'none') return mark('idle', 'Not linked')
  return mark('idle', 'Linked', ...name, link.state)
}

// The short words of the table. The tooltip of each has the full text.
export function copyWord({ copy: c }: ArtifactRow): string {
  if (!c) return 'No version'
  if (c.state === 'refused') return 'Refused'
  if (c.state === 'failed') return 'Failed'
  if (c.state === 'waiting') return 'Waiting'
  if (c.private) return 'Private'
  return c.static ? 'Static' : `v${c.version}`
}

export function sessionWord(link: ArtifactSessionLink | undefined): string {
  if (!link || link.state === 'none') return ''
  return link.state.charAt(0).toUpperCase() + link.state.slice(1)
}

// The newest change of the artifact: a version, or the draft.
export const changedAt = (row: ArtifactRow): number =>
  Math.max(Date.parse(row.updatedAt), row.draft ? Date.parse(row.draft.at) : 0)

export function ago(at: number, now: number): string {
  const minutes = Math.floor((now - at) / 60_000)
  if (minutes < 1) return 'now'
  if (minutes < 60) return `${minutes} min ago`
  if (minutes < 24 * 60) return `${Math.floor(minutes / 60)} h ago`
  return `${Math.floor(minutes / (24 * 60))} d ago`
}

const notPublished = (row: ArtifactRow) => row.copy?.state === 'refused' || row.copy?.state === 'failed'
// A put writes the draft files some milliseconds after it sets updatedAt.
const draftChanged = (row: ArtifactRow) =>
  row.draft !== undefined && Date.parse(row.draft.at) - Date.parse(row.updatedAt) > 1000

// The state filter of the app (ArtifactsStateFilter). A static copy and a private copy are published.
export const STATE_FILTERS: { value: string; label: string; match(row: ArtifactRow): boolean }[] = [
  { value: 'draftChanged', label: 'Draft changed', match: draftChanged },
  { value: 'noVersion', label: 'No version yet', match: (r) => !r.copy },
  { value: 'waiting', label: 'Waiting', match: (r) => r.copy?.state === 'waiting' },
  { value: 'published', label: 'Published', match: (r) => r.copy?.state === 'published' },
  { value: 'notPublished', label: 'Not published', match: notPublished },
]

type FilterName = 'kind' | 'project' | 'state' | 'ticket' | 'id'
export type Filters = Partial<Record<FilterName, string | undefined>>

export function filtersOf(params: Record<string, string>, query: URLSearchParams): Filters {
  const get = (name: string) => query.get(name) ?? undefined
  return {
    project: params.project?.toUpperCase(),
    kind: get('kind'),
    state: get('state'),
    ticket: get('ticket')?.toUpperCase(),
    id: get('id'),
  }
}

export function projectsOf(row: ArtifactRow): string[] {
  const keys = row.tickets.map((t) => t.slice(0, t.lastIndexOf('-')))
  return [...new Set(row.project ? [row.project, ...keys] : keys)]
}

// The rows that pass the filters, the newest change first.
export function listRows(rows: ArtifactRow[], f: Filters): ArtifactRow[] {
  const state = STATE_FILTERS.find((s) => s.value === f.state)
  const tests: ((r: ArtifactRow) => boolean)[] = [
    (r) => !f.id || r.id === f.id,
    (r) => !f.kind || r.kind === f.kind,
    (r) => !f.project || projectsOf(r).includes(f.project),
    (r) => !f.ticket || r.tickets.includes(f.ticket),
    (r) => !state || state.match(r),
  ]
  return rows
    .filter((r) => tests.every((t) => t(r)))
    .sort((a, b) => changedAt(b) - changedAt(a) || a.id.localeCompare(b.id))
}

const SORT_KEYS: Record<string, (row: ArtifactRow) => string | number> = {
  name: (r) => r.title || r.name,
  type: (r) => kindOf(r.kind ?? 'html').word,
  ticket: (r) => r.tickets[0] ?? '',
  machine: (r) => r.machine,
  changed: changedAt,
  published: copyWord,
  session: (r) => sessionWord(r.session),
}

const NEWEST: Sort = { by: 'changed', down: true }

// The sort of the URL: "name" is ascending, "-changed" is descending.
export function sortOf(param: string | null): Sort {
  const down = param?.startsWith('-') ?? false
  const by = param?.slice(down ? 1 : 0) ?? ''
  return by in SORT_KEYS ? { by, down } : NEWEST
}

export function sortParam({ by, down }: Sort): string | undefined {
  if (by === NEWEST.by && down === NEWEST.down) return undefined
  return down ? `-${by}` : by
}

// A row with no value stays at the end, in both directions.
export function sortRows(rows: ArtifactRow[], sort: Sort): ArtifactRow[] {
  const key = SORT_KEYS[sort.by] ?? changedAt
  const order = sort.down ? -1 : 1
  return [...rows].sort((a, b) => {
    const [x, y] = [key(a), key(b)]
    const by =
      x === '' || y === ''
        ? Number(x === '') - Number(y === '')
        : order *
          (typeof x === 'number' ? x - Number(y) : x.localeCompare(String(y), undefined, { numeric: true }))
    return by || a.id.localeCompare(b.id)
  })
}

// The one line that answers the question of the page: what needs a look.
export function answer(rows: ArtifactRow[]): string {
  const count = (n: number, one: string, many: string) =>
    n === 1 ? `1 artifact ${one}` : `${n} artifacts ${many}`
  const waiting = rows.filter((r) => r.copy?.state === 'waiting').length
  if (waiting) return count(waiting, 'waits for a target', 'wait for a target')
  const failed = rows.filter(notPublished).length
  if (failed) return count(failed, 'is not published', 'are not published')
  const drafts = rows.filter(draftChanged).length
  if (drafts) return count(drafts, 'has a changed draft', 'have a changed draft')
  return rows.length === 1 ? '1 artifact' : `${rows.length} artifacts`
}

// Where a click on an artifact goes. here is the machine that serves the browser.
export type Viewer = { href: string } | { off: string }

const LOOPBACK = ['127.0.0.1', 'localhost', '[::1]']

export function viewer(link: string, machine: string, here: string | undefined): Viewer {
  const url = new URL(link)
  if (machine === here) return { href: url.pathname }
  if (LOOPBACK.includes(url.hostname)) return { off: `Tailscale is off on ${machine}.` }
  return { href: link }
}

// Where a click on a row goes: an artifact of this machine opens in the app.
export function openRow(
  row: ArtifactRow,
  here: string | undefined,
  version?: number,
): { to: string } | Viewer {
  if (row.machine !== here)
    return viewer(version ? `${row.local}/v/${version}` : row.local, row.machine, here)
  return { to: `artifacts/view/${encodeURIComponent(row.id)}${version ? `?v=${version}` : ''}` }
}

// The link of the copy on its target. Only a web address opens. A copy on This Mac is the artifact page itself.
export function copyTarget(row: ArtifactRow, here: string | undefined): Viewer | undefined {
  if (!row.copy) return
  if (row.copy.target === 'mac') return viewer(row.local, row.machine, here)
  const url = row.copy.url
  return url && /^https?:\/\//.test(url) ? { href: url } : undefined
}

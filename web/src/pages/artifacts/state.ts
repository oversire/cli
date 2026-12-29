import type { ArtifactRow, ArtifactSessionLink } from '../../api/wire/artifact'
import type { IconName } from '../../ui/Icon'
import type { StatusKind } from '../../ui/StatusGlyph'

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

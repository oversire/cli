// The sections of the project settings and the values that each write sends.
import type { ProjectTrackerSettings } from '../../../api/wire/project-look'

const LOCAL = [
  'appearance',
  'links',
  'memory',
  'sessions',
  'review',
  'epics',
  'tests',
  'notifications',
] as const
const TRACKER = ['general', 'workflow', 'labels', 'members', 'features'] as const

export type SectionId = (typeof LOCAL)[number] | (typeof TRACKER)[number]
export const LOCAL_SECTIONS: readonly SectionId[] = LOCAL

export const SECTION_TITLES: Record<SectionId, string> = {
  appearance: 'Appearance',
  links: 'Links',
  memory: 'Vision and memory',
  sessions: 'Work',
  review: 'Review',
  epics: 'Epics',
  tests: 'Tests',
  notifications: 'Notifications',
  general: 'General',
  workflow: 'Workflow',
  labels: 'Labels',
  members: 'Members',
  features: 'Features',
}

export const sectionOf = (sub: string | undefined): SectionId =>
  [...LOCAL, ...TRACKER].find((s) => s === sub) ?? 'appearance'

export const isTracker = (s: SectionId): boolean => (TRACKER as readonly string[]).includes(s)

// A section of the tracker shows only when the adapter gives it.
export function trackerSections(s: ProjectTrackerSettings | undefined): SectionId[] {
  if (!s) return ['general']
  const has: Record<(typeof TRACKER)[number], boolean> = {
    general: true,
    workflow: s.statuses.length > 0,
    labels: s.labels.length > 0 || s.editable.includes('labels'),
    members: s.members.length > 0,
    features: Object.keys(s.features).length > 0,
  }
  return TRACKER.filter((id) => has[id])
}

// The keys of one project in the section "projects" of the settings book.
export type ProjectLocal = {
  icon?: string
  color?: string
  categories?: Record<string, string>
  github?: string[]
  prompt?: string
  closeDoneEpics?: boolean
  foldSubitems?: boolean
}
export type ProjectsValue = {
  settings?: Record<string, ProjectLocal>
  runtime?: { agent?: string; prompt?: string }
}

// The values of settings.set for one key of a project. null removes the key. The book does not make the
// entry of a project from a path, so a project with no entry gets a whole one.
export function projectValues(
  value: ProjectsValue,
  project: string,
  path: string[],
  v: unknown,
): Record<string, unknown> {
  if (value.settings?.[project]) return { [['settings', project, ...path].join('.')]: v }
  if (v === null) return {}
  const entry = path.reduceRight<unknown>((inner, key) => ({ [key]: inner }), v)
  return { [`settings.${project}`]: entry }
}

// The Okabe-Ito colors, with the name of each one.
export const COLORS: [hex: string, name: string][] = [
  ['#E69F00', 'Orange'],
  ['#56B4E9', 'Sky blue'],
  ['#009E73', 'Green'],
  ['#F0E442', 'Yellow'],
  ['#0072B2', 'Blue'],
  ['#D55E00', 'Vermilion'],
  ['#CC79A7', 'Purple'],
  ['#999999', 'Gray'],
]

export const labelColor = (count: number): string => COLORS[count % COLORS.length]?.[0] ?? '#999999'

export function iconChoices(
  github: string[],
  has: { upload: boolean; tracker: string | undefined; current: string },
): { value: string; label: string }[] {
  const links = github.flatMap((g) => {
    const owner = g.split('/')[0] ?? g
    return g.includes('/') ? [`repo:${g}`, `org:${owner}`] : [`org:${owner}`]
  })
  const values = [
    'auto',
    ...(has.upload ? ['upload'] : []),
    ...(has.tracker ? ['tracker'] : []),
    ...links,
    'letter',
  ]
  if (!values.includes(has.current)) values.push(has.current)
  const label = (v: string) => {
    if (v === 'auto') return 'Auto'
    if (v === 'upload') return 'Your image'
    if (v === 'tracker') return `${has.tracker ?? 'Tracker'} logo`
    if (v === 'letter') return 'Letter'
    return v.startsWith('org:') ? `${v.slice(4)} avatar` : v.slice(5)
  }
  return [...new Set(values)].map((value) => ({ value, label: label(value) }))
}

// The repos of the workspace folder with no link, then the tracked repos with the name of the project.
export function linkSuggestions(
  project: { identifier: string; name: string },
  repos: string[],
  linked: string[],
  missing: string[],
): string[] {
  const words = [project.identifier.toLowerCase(), project.name.toLowerCase().replaceAll(' ', '-')]
  const named = repos.filter((r) => {
    const name = r.split('/').at(-1)?.toLowerCase() ?? ''
    return words.some((w) => name === w || name.startsWith(`${w}-`) || name.endsWith(`-${w}`))
  })
  const have = new Set(linked.map((l) => l.toLowerCase()))
  return [...new Set([...missing, ...named])]
    .filter((r) => !have.has(r.toLowerCase()) && !have.has((r.split('/')[0] ?? r).toLowerCase()))
    .slice(0, 6)
}

export const CATEGORIES: { value: string; label: string }[] = [
  { value: 'todo', label: 'Todo' },
  { value: 'progress', label: 'In progress' },
  { value: 'review', label: 'In review' },
  { value: 'blocked', label: 'Blocked' },
  { value: 'done', label: 'Done' },
]

// The edits of the tracker settings that are not saved. It holds only the values that are not the saved ones.
export type Draft = {
  name?: string
  description?: string
  lead?: string | null
  defaultAssignee?: string | null
  visibility?: 'public' | 'private'
  features?: Record<string, boolean>
}

export function edit<K extends Exclude<keyof Draft, 'features'>>(
  draft: Draft,
  saved: ProjectTrackerSettings,
  field: K,
  value: NonNullable<Draft[K]> | null,
): Draft {
  const next: Draft = { ...draft }
  const old = {
    name: saved.name,
    description: saved.description ?? '',
    lead: saved.lead?.id ?? null,
    defaultAssignee: saved.defaultAssignee?.id ?? null,
    visibility: saved.visibility,
  }[field]
  if (value === old) delete next[field]
  else next[field] = value as Draft[K]
  return next
}

export function editFeature(draft: Draft, saved: ProjectTrackerSettings, name: string, on: boolean): Draft {
  const { features: old = {}, ...rest } = draft
  const { [name]: _, ...features } = old
  if (saved.features[name] !== on) features[name] = on
  return Object.keys(features).length ? { ...rest, features } : rest
}

export const draftFields = (draft: Draft): string =>
  Object.keys(draft)
    .map((k) => (k === 'lead' ? 'project lead' : k === 'defaultAssignee' ? 'default assignee' : k))
    .sort()
    .join(', ')

export const MAX_TEXT = 500 // of the north star and of a fact, as the daemon has it

export function counter(text: string): { over: boolean; text: string } {
  const n = [...text.trim()].length
  return n > MAX_TEXT
    ? { over: true, text: `${n} / ${MAX_TEXT}, ${n - MAX_TEXT} over the limit` }
    : { over: false, text: `${n} / ${MAX_TEXT}` }
}

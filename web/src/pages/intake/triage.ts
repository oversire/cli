// The texts and the calls of the intake page and of the Enhance review.
import type { EnhanceChange, EnhanceView, IntakeRow } from '../../api/wire/intake'

export type Call = { id: string; args: Record<string, unknown> }

// The decisions of one item, with their keys.
export const DECISIONS = [
  { id: 'accept', label: 'Accept', key: '1' },
  { id: 'merge', label: 'Merge into', key: '2' },
  { id: 'decline', label: 'Decline', key: '3' },
  { id: 'queue', label: 'Accept and queue', key: 'q' },
  { id: 'snooze', label: 'Snooze', key: 'h' },
] as const
export type Decision = (typeof DECISIONS)[number]['id']

export const SNOOZE = [
  { days: 1, label: '1 day' },
  { days: 3, label: '3 days' },
  { days: 7, label: '1 week' },
  { days: 14, label: '2 weeks' },
  { days: 30, label: '1 month' },
]

export const PRIORITIES = ['urgent', 'high', 'medium', 'low', 'none']

// The name of an item in links and in Enhance: its key, else its intake id.
export const subject = (row: IntakeRow): string => row.key ?? row.id
export const pathOf = (row: IntakeRow): string => `intake/${row.project}/${row.id}`
const of = (row: IntakeRow) => ({ project: row.project, id: row.id })

// Merge needs a target: the dialog makes its call with mergeCall.
export function decision(kind: Exclude<Decision, 'merge'>, row: IntakeRow, days = 1): Call {
  switch (kind) {
    case 'accept':
      return { id: 'intake.accept', args: of(row) }
    case 'queue':
      return { id: 'intake.accept', args: { ...of(row), queue: true } }
    case 'decline':
      return { id: 'intake.decline', args: of(row) }
    case 'snooze':
      return { id: 'intake.snooze', args: { ...of(row), days } }
  }
}

export const mergeCall = (row: IntakeRow, key: string): Call => ({
  id: 'intake.merge',
  args: { ...of(row), of: key.trim().toUpperCase() },
})

export const deleteCall = (row: IntakeRow): Call => ({ id: 'intake.delete', args: of(row) })

export function declineQuestion(row: IntakeRow) {
  return { title: 'Decline this item?', body: row.title, yes: 'Decline', risk: true }
}

export const DELETE_QUESTION = {
  title: 'Delete this item?',
  body: 'The tracker deletes the item and its work item. You cannot undo this.',
  yes: 'Delete',
  risk: true,
}

// The item that shows after a decision on id.
export function nextAfter(rows: IntakeRow[], id: string): IntakeRow | undefined {
  const at = rows.findIndex((r) => r.id === id)
  return rows[at + 1] ?? (at > 0 ? rows[at - 1] : undefined)
}

export function beside(rows: IntakeRow[], id: string, by: 1 | -1): IntakeRow | undefined {
  return rows[rows.findIndex((r) => r.id === id) + by]
}

export function headline(n: number): string {
  if (n === 0) return 'The intake is empty'
  return n === 1 ? '1 item needs a decision' : `${n} items need a decision`
}

export function todayCount(rows: IntakeRow[], now: Date): number {
  return rows.filter((r) => new Date(r.createdAt).toDateString() === now.toDateString()).length
}

export function when(iso: string, now: number): string {
  const minutes = Math.floor((now - Date.parse(iso)) / 60_000)
  if (!(minutes >= 1)) return 'now'
  if (minutes < 60) return `${minutes} min`
  if (minutes < 24 * 60) return `${Math.floor(minutes / 60)} h`
  return `${Math.floor(minutes / (24 * 60))} d`
}

export const sizeText = (bytes: number): string =>
  bytes < 1024 * 1024
    ? `${Math.max(1, Math.round(bytes / 1024))} KB`
    : `${(bytes / 1024 / 1024).toFixed(1)} MB`

export const FILE_LIMIT = 10 * 1024 * 1024

export function verdictWord(verdict: string): string {
  if (verdict === 'off_vision') return 'Off vision'
  if (verdict === 'not_reproduced') return 'Not reproduced'
  return verdict.charAt(0).toUpperCase() + verdict.slice(1)
}

// The box of the intake page: what the Enhance of the item suggests.
export function suggestion(view: EnhanceView) {
  const r = view.result
  if (!r || view.state !== 'ready') return undefined
  const decide: Decision =
    r.verdict === 'duplicate' && view.changes.some((c) => c.kind === 'duplicate')
      ? 'merge'
      : r.verdict === 'off_vision' || r.verdict === 'not_reproduced'
        ? 'decline'
        : 'accept'
  return {
    decide,
    title: `${verdictWord(r.verdict)}: ${DECISIONS.find((d) => d.id === decide)?.label}`,
    reason: r.findings[0] ?? '',
    tags: [...(r.priority ? [r.priority] : []), ...r.labels],
    duplicate: view.changes.find((c) => c.kind === 'duplicate')?.value,
  }
}

// The review of an Enhance.

const RELATION_WORDS: Record<string, string> = {
  blockedBy: 'Blocked by',
  blocks: 'Blocks',
  relatesTo: 'Relates to',
}

export function changeLabel(c: EnhanceChange): string {
  switch (c.kind) {
    case 'description':
      return 'New description'
    case 'priority':
      return c.old && c.old !== 'none' ? `Priority ${c.value}, was ${c.old}` : `Priority ${c.value}`
    case 'label':
      return `Label ${c.value}`
    case 'duplicate':
      return `Duplicate of ${c.value}`
    default:
      return `${RELATION_WORDS[c.relation ?? ''] ?? 'Relates to'} ${c.value}`
  }
}

// The old and the new description. The new one ends with the old text in "Original note".
export function sides(view: EnhanceView) {
  const change = view.changes.find((c) => c.kind === 'description')
  return {
    now: change?.old ?? view.original,
    next: (view.result?.description ?? '').split(/^## Original note\s*$/im)[0]?.trim() ?? '',
  }
}

export function applyCall(
  view: EnhanceView,
  unchecked: ReadonlySet<string>,
  how: 'apply' | 'accept' | 'queue',
): Call {
  const skip = view.changes.map((c) => c.id).filter((id) => unchecked.has(id))
  return {
    id: 'enhance.apply',
    args: {
      target: view.target,
      ...(skip.length ? { skip } : {}),
      ...(how === 'accept' ? { accept: true } : {}),
      ...(how === 'queue' ? { queue: true } : {}),
    },
  }
}

// An apply that skips each change and does not accept discards the result.
export const discardCall = (view: EnhanceView): Call =>
  applyCall(view, new Set(view.changes.map((c) => c.id)), 'apply')

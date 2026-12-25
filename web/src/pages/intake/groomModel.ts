// The lines of a Groom review: their groups, the checked ones and the calls.
import type { GroomProposal, GroomReview } from '../../api/wire/groom'
import type { Call } from './triage'

// The kinds with a check box, in their order. Vague lines write nothing.
export const GROUPS = [
  {
    kind: 'merge',
    mark: '⇉',
    title: 'Merge',
    note: 'Items about the same problem become one.',
    writes:
      'the kept item gets the new description. Each other item gets "Merged into KEY", the duplicate relation and the Cancelled state.',
    failed: 'Merge',
  },
  {
    kind: 'done',
    mark: '✓',
    title: 'Done',
    note: 'The code already does it.',
    writes: 'the Done state and a comment with the evidence.',
    failed: 'Close',
  },
  {
    kind: 'obsolete',
    mark: '⊘',
    title: 'Obsolete',
    note: 'The item is no longer valid.',
    writes: 'the Cancelled state and a comment with the reason.',
    failed: 'Close',
  },
  {
    kind: 'fold',
    mark: '↳',
    title: 'Fold',
    note: 'The item becomes a sub-item.',
    writes: 'the parent.',
    failed: 'Parent',
  },
  {
    kind: 'relate',
    mark: '↔',
    title: 'Relate',
    note: 'A link in the tracker.',
    writes: 'the relation.',
    failed: 'Relation',
  },
] as const

export const lineID = (p: GroomProposal): string => `${p.kind}:${p.keys.join(',')}`

const RELATIONS: Record<string, string> = {
  blocked_by: 'Blocked by',
  blocks: 'Blocks',
  relates_to: 'Relates to',
}

export const relationText = (p: GroomProposal): string =>
  `${RELATIONS[p.relation?.kind ?? ''] ?? 'Relates to'} ${p.relation?.key ?? ''}`

// A line that lacks a part cannot be written.
function complete(p: GroomProposal): boolean {
  switch (p.kind) {
    case 'merge':
      return p.keys.length >= 2 && p.keys.includes(p.keep ?? '')
    case 'fold':
      return p.keys.length === 1 && !!p.parent
    case 'relate':
      return p.keys.length === 1 && !!RELATIONS[p.relation?.kind ?? ''] && !!p.relation?.key
    default:
      return p.keys.length > 0
  }
}

export function splitLines(review: GroomReview) {
  const all = (review.result?.proposals ?? []).filter(complete)
  return {
    changes: all.filter((p) => GROUPS.some((g) => g.kind === p.kind)),
    vague: all.filter((p) => p.kind === 'vague'),
  }
}

export const sureLines = (changes: GroomProposal[]): Set<string> =>
  new Set(changes.filter((p) => p.confidence === 'sure').map(lineID))

// The open items that the lines close.
export function closed(lines: GroomProposal[]): number {
  return lines.reduce((n, p) => {
    if (p.kind === 'merge') return n + p.keys.length - 1
    return n + (p.kind === 'done' || p.kind === 'obsolete' ? p.keys.length : 0)
  }, 0)
}

export type Pending = { review: GroomReview; lines: GroomProposal[]; enhance: boolean; begin: boolean }

// What Apply sends. The vague lines go with it only when Enhance follows.
export function applyCall(project: string, pending: Pending): Call {
  const vague = pending.enhance ? splitLines(pending.review).vague : []
  return {
    id: 'groom.apply',
    args: {
      project,
      lines: [...pending.lines, ...vague],
      intake: pending.review.intake,
      begin: pending.begin,
      review: pending.review.at,
    },
  }
}

// The vague items that get an Enhance. An item that a line merged away gets none.
export function toEnhance(vague: string[], lines: GroomProposal[]): string[] {
  const merged = new Set(
    lines.filter((p) => p.kind === 'merge').flatMap((p) => p.keys.filter((k) => k !== p.keep)),
  )
  return vague.filter((k) => !merged.has(k))
}

export const changes = (n: number): string => (n === 1 ? '1 change' : `${n} changes`)

export const headline = (n: number): string => `${changes(n)} for your yes`

export function failedText(line: GroomProposal, error: string): string {
  const word = GROUPS.find((g) => g.kind === line.kind)?.failed ?? 'Change'
  return `${word} not written: ${error}`
}

// The work time of a run that runs.
export function workTime(review: GroomReview, now: number): string {
  const seconds = review.worked + Math.max(0, (now - Date.parse(review.at)) / 1000)
  return `${Math.floor(seconds / 60)} min`
}

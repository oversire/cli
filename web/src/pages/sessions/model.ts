// The state, the group and the texts of one session row.
import type { QuestionRow, SessionRow } from '../../api/wire/daemon'
import type { StatusKind } from '../../ui/StatusGlyph'

export type GroupId = 'you' | 'run' | 'done' | 'stopped'
export const GROUPS: { id: GroupId; title: string }[] = [
  { id: 'you', title: 'Needs you' },
  { id: 'run', title: 'Runs' },
  { id: 'done', title: 'Done' },
  { id: 'stopped', title: 'Stopped' },
]

export type Mark = { group: GroupId; state: StatusKind; word: string }

const needsYou: Mark = { group: 'you', state: 'you', word: 'Needs you' }
const MARKS: Record<string, Mark> = {
  needsInput: needsYou,
  waiting: needsYou,
  starting: { group: 'run', state: 'run', word: 'Starts' },
  working: { group: 'run', state: 'run', word: 'Runs' },
  done: { group: 'done', state: 'pass', word: 'Done' },
  failed: { group: 'stopped', state: 'stop', word: 'Stopped' },
}

export function markOf(row: SessionRow, asked: boolean): Mark {
  if (asked) return needsYou
  if (row.state === 'limited') {
    // With no planned resume, the user decides.
    const planned = row.limit?.resume === 'planned' || row.limit?.resume === 'sent'
    return planned
      ? { group: 'run', state: 'wait', word: 'Waits for the limit' }
      : { group: 'you', state: 'you', word: 'Limit reached' }
  }
  return MARKS[row.state] ?? { group: 'run', state: 'idle', word: row.state }
}

export const isOpen = (mark: Mark) => mark.group === 'you' || mark.group === 'run'

export function openQuestion(list: QuestionRow[], row: SessionRow): QuestionRow | undefined {
  return list.find(
    (q) => q.machine === row.machine && q.session === row.id && (q.state === 'open' || q.state === 'sending'),
  )
}

// "claude, personal, on mbp"
export function who(row: SessionRow): string {
  const account = row.account?.slice(row.account.indexOf(':') + 1)
  return [row.agent, account, `on ${row.machine}`].filter(Boolean).join(', ')
}

export function age(since: string, now: number): string {
  const min = Math.floor((now - new Date(since).getTime()) / 60_000)
  if (!(min >= 1)) return 'now'
  if (min < 60) return `${min} min`
  if (min < 24 * 60) return `${Math.floor(min / 60)} h`
  return `${Math.floor(min / (24 * 60))} d`
}

export const sessionPath = (row: { machine: string; id: string }) =>
  `session/${encodeURIComponent(row.id)}?machine=${encodeURIComponent(row.machine)}`

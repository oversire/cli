// What the daemon knows of the items, and the order of the epics.
import type { EpicRow, ItemRow, NeedsRow } from '../../api/wire/work'
import type { Marks } from '../work-kit/item'
import type { Queue } from '../work-kit/reads'

export type Session = { key?: string; state: string }

// The needs kinds that wait for the user, and the kinds that put an item first in In progress.
const WAIT = new Set(['question', 'permission', 'gate', 'needsInput', 'blocked', 'stepEnded', 'roundLimit'])
const URGENT = new Set(['stuck', 'runFailed'])

const isWorking = (s: Session) => s.state === 'working' || s.state === 'starting'

export function marksOf(
  needs: NeedsRow[],
  sessions: Session[],
  queue: Queue | undefined,
  cleanup: Record<string, unknown>,
): Marks {
  const keys = (kinds: Set<string>) => new Set(needs.filter((r) => kinds.has(r.kind)).map((r) => r.key))
  return {
    needs: keys(WAIT),
    urgent: keys(URGENT),
    working: new Set(sessions.filter(isWorking).map((s) => s.key ?? '')),
    queued: new Set(queue?.lanes.flatMap((l) => l.entries.map((e) => e.key))),
    cleanup: new Set(Object.keys(cleanup)),
  }
}

type EpicFilter = { project: string; mine: boolean; done: boolean }

export const closed = (e: EpicRow) => e.state === 'done' || e.state === 'canceled'

// Late epics come first, then the nearest end. An epic with no end comes last.
export function shownEpics(epics: EpicRow[], f: EpicFilter): EpicRow[] {
  return epics
    .filter((e) => (!f.project || e.project === f.project) && (!f.mine || e.mine) && (f.done || !closed(e)))
    .sort(
      (a, b) =>
        (b.lateDays ?? 0) - (a.lateDays ?? 0) ||
        (a.targetDate || '9999').localeCompare(b.targetDate || '9999') ||
        a.title.localeCompare(b.title),
    )
}

// The count of the sessions that work on an item of the epic.
export function agentsOn(epic: EpicRow, items: ItemRow[], sessions: Session[]): number {
  const keys = new Set(
    items.filter((i) => i.epic === epic.shortId && i.project === epic.project).map((i) => i.key),
  )
  return sessions.filter((s) => isWorking(s) && keys.has(s.key ?? '')).length
}

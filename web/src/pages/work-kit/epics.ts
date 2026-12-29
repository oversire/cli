// The order of the epics, and who works on one.
import type { EpicRow, ItemRow } from '../../api/wire/work'
import { isWorking, type Session } from './reads'

type EpicFilter = { project: string; mine: boolean; done: boolean }

export const closed = (e: EpicRow) => e.state === 'done' || e.state === 'canceled'

// A done epic with an item that is not done. The user can open it again.
export const openAfterClose = (e: EpicRow): boolean => e.state === 'done' && e.done < e.total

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

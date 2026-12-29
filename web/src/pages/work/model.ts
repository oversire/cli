// What the daemon knows of the items.
import type { NeedsRow } from '../../api/wire/work'
import type { Marks } from '../work-kit/item'
import { isWorking, type Queue, type Session } from '../work-kit/reads'

// The needs kinds that wait for the user, and the kinds that put an item first in In progress.
const WAIT = new Set(['question', 'permission', 'gate', 'needsInput', 'blocked', 'stepEnded', 'roundLimit'])
const URGENT = new Set(['stuck', 'runFailed'])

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

// A plan for the tests. Today is Monday, Nov 2. A test gives the start day of each item, as the daemon does.
import type { PlanItem, ProjectPlan } from '../../api/wire/plan'
import { addDays } from './mapModel'

const TODAY = '2026-11-02'

export type Fixture = {
  epic?: string
  start?: number
  days?: number
  blockers?: string[]
  external?: string[]
  blocks?: string[] // items of other projects that wait for this one
  state?: PlanItem['state']
  critical?: boolean
  started?: boolean
}

function item(key: string, f: Fixture, items: Record<string, Fixture>): PlanItem {
  const { start = 0, days = 2, blocks = [], ...rest } = f
  const slot =
    f.state === 'done'
      ? {}
      : { start: addDays(TODAY, start), end: addDays(TODAY, start + days - 1), slack: f.critical ? 0 : 2 }
  const own = Object.keys(items).filter((k) => items[k]?.blockers?.includes(key))
  return {
    key,
    title: `Title ${key}`,
    epic: '',
    state: f.blockers || f.external ? 'waits' : 'ready',
    critical: false,
    noSpec: false,
    planning: false,
    started: false,
    blockers: [],
    external: [],
    ...rest,
    days,
    ...slot,
    dependents: [...own, ...blocks],
  }
}

export function planOf(items: Record<string, Fixture>, epics: string[] = []): ProjectPlan {
  const rows = Object.entries(items).map(([key, f]) => item(key, f, items))
  const ends = rows.flatMap((i) => (i.end ? [i.end] : []))
  return {
    project: 'OV',
    start: TODAY,
    end: ends.sort().at(-1) ?? TODAY,
    items: rows,
    edges: rows.flatMap((i) => i.blockers.map((from) => ({ from, to: i.key }))),
    epics: epics.map((id) => ({ id, name: `Epic ${id}`, done: 0, total: 0, late: 0 })),
    external: [],
    relations: { loaded: rows.length, total: rows.length, failed: 0 },
  }
}

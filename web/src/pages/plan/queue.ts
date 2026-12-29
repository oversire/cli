// The rows, the texts and the calls of the two queue pages.
import type { AutopilotStatus } from '../../api/wire/app-call'
import type { QueuePlanLine, QueueProject } from '../../api/wire/plan'
import type { StatusKind } from '../../ui/StatusGlyph'
import type { NextRow } from '../work-kit/queue'
import { count } from './mapModel'

export type Call = [id: string, args: Record<string, unknown>]

// Only the pins move: an item with no pin follows the map order.
export function canMove(rows: NextRow[], at: number, by: -1 | 1): boolean {
  return !!rows[at]?.pinned && !!rows[at + by]?.pinned
}

export function moveCall(rows: NextRow[], key: string, by: -1 | 1): Call | undefined {
  const at = rows.findIndex((r) => r.key === key)
  return canMove(rows, at, by) ? ['queue.move', { key, by }] : undefined
}

// The queue starts an entry only, so an item of the map order goes into the queue first.
export function startCalls(row: { key: string; entry: boolean }): Call[] {
  const start: Call = ['queue.start', { key: row.key }]
  return row.entry ? [start] : [['queue.add', { key: row.key }], start]
}

export function acceptCall(id: string, lines: QueuePlanLine[], unchecked: ReadonlySet<number>): Call {
  return ['plan.accept', { id, drop: lines.map((l) => l.index).filter((i) => unchecked.has(i)) }]
}

// "14:00" today, else "Nov 4, 14:00".
export function timeText(iso: string, now: Date): string {
  const at = new Date(iso)
  const time = at.toLocaleTimeString('en-GB', { hour: '2-digit', minute: '2-digit' })
  if (at.toDateString() === now.toDateString()) return time
  return `${at.toLocaleDateString('en-US', { month: 'short', day: 'numeric' })}, ${time}`
}

export type Words = { state: StatusKind; title: string; body: string }

export function autopilotWords(a: AutopilotStatus, now: Date): Words {
  if (a.state === 'off')
    return {
      state: 'idle',
      title: 'Autopilot off',
      body: 'An item starts only when you start it. The order and the pins stay.',
    }
  if (a.state === 'paused') {
    const until = a.pausedBy === 'all' ? a.allPausedUntil : a.until
    const who = a.pausedBy === 'all' ? 'All projects paused' : 'Paused'
    const running = a.running?.length ?? 0
    const finish = running
      ? ` ${count(running, 'running step')} ${running === 1 ? 'finishes' : 'finish'}.`
      : ''
    return {
      state: 'stop',
      title: until ? `${who} until ${timeText(until, now)}` : who,
      body: `No new item starts.${finish}`,
    }
  }
  return { state: 'run', title: 'Autopilot on', body: whyWaits(a, now) }
}

// Why autopilot starts no item now, or "".
function whyWaits(a: AutopilotStatus, now: Date): string {
  if (a.refusal || a.note) return a.refusal || a.note || ''
  const held = a.limited?.[0]
  if (!held) return ''
  const until = held.resetsAt ? ` until ${timeText(held.resetsAt, now)}` : ''
  const why = held.why === 'ahead' ? 'is ahead of its pace' : 'is at its account limit'
  return `${held.agent} ${why}${until}. A new start that uses it waits.`
}

const STOPS: Record<string, { state: StatusKind; word: string }> = {
  input: { state: 'warn', word: 'Needs your answer' },
  'merge-conflict': { state: 'fail', word: 'Merge conflict' },
  decision: { state: 'you', word: 'Decision' },
  'review-gaps': { state: 'you', word: 'Review gaps' },
  'account-limit': { state: 'wait', word: 'Account limit' },
  blocked: { state: 'fail', word: 'Failed test' },
  'step-ended': { state: 'you', word: 'No verdict' },
  'start-failed': { state: 'fail', word: 'Failed start' },
  'plan-review': { state: 'you', word: 'Plan review' },
}

export const stopWords = (why: string): { state: StatusKind; word: string } =>
  STOPS[why] ?? { state: 'you', word: why }

export const slotText = (p: QueueProject): string =>
  `${p.autopilot.busy ?? p.lane.running.length} of ${count(p.slots, 'slot')} busy`

// The events of the queue of a project, from the start of today.
export function todayQuery(project: string, now: Date): Record<string, string | number> {
  const since = new Date(now.getFullYear(), now.getMonth(), now.getDate()).toISOString()
  return { project, since, kinds: 'queue.*,autopilot.*,plan.*', limit: 200, newest: 1 }
}

// The rows of the queue of a project. The queue pages and the summary of a project use them.
import { useResource } from '../../api/resource'
import type { QueueProject, QueueView } from '../../api/wire/plan'
import { read } from './reads'

// short is the first part of why.
export type NextRow = {
  key: string
  title: string
  entry: boolean
  pinned: boolean
  why: string
  short: string
}
export type WaitRow = { key: string; title: string; text: string; entry: boolean }

export const useQueues = (project?: string) =>
  useResource(
    `plan.queue:${project ?? ''}`,
    (signal) => read<QueueView>('queue.view', project ? { project } : {}, signal),
    ['state/store', 'state/feed', 'state/sessions', 'state/runs'],
  )

const reason = (why: string, slack: number | undefined, unblocks: number): string[] =>
  [
    why === 'pinned' && 'Pinned',
    why === 'critical' && 'Sets the end date',
    why === 'slack' && slack !== undefined && `${slack} ${slack === 1 ? 'day' : 'days'} of slack`,
    why === 'not planned' && 'Not planned',
    unblocks > 0 && `unblocks ${unblocks}`,
  ].filter((part): part is string => !!part)

const told = (parts: string[]) => ({ why: parts.join(', '), short: parts[0] ?? '' })

const busy = (p: QueueProject) => new Set(p.lane.running.map((r) => r.key))

// The entries of the lane that have no hold, then the ready items of the map order that are not in the lane.
export function nextRows(p: QueueProject): NextRow[] {
  const running = busy(p)
  const order = new Map(p.order.map((o) => [o.key, o]))
  const entries = p.lane.entries
    .filter((e) => !e.held && !running.has(e.key))
    .map((e): NextRow => {
      const o = order.get(e.key)
      const parts = e.pinned ? ['Pinned'] : o ? reason(o.why, o.slack, o.unblocks) : [e.why]
      return { key: e.key, title: e.title, entry: true, pinned: e.pinned, ...told(parts) }
    })
  const known = new Set([...p.lane.entries.map((e) => e.key), ...running])
  const rest = p.order
    .filter((o) => !o.hold && !known.has(o.key))
    .map((o): NextRow => {
      const pinned = p.lane.pins.includes(o.key)
      return {
        key: o.key,
        title: o.title,
        entry: false,
        pinned,
        ...told(reason(o.why, o.slack, o.unblocks)),
      }
    })
  return [...entries, ...rest]
}

export function waitRows(p: QueueProject): WaitRow[] {
  const running = busy(p)
  const entries = p.lane.entries
    .filter((e) => e.held && !running.has(e.key))
    .map((e) => ({ key: e.key, title: e.title, text: e.waits || 'Held', entry: true }))
  const known = new Set([...p.lane.entries.map((e) => e.key), ...running])
  const rest = p.order.flatMap((o) =>
    o.hold && !known.has(o.key) ? [{ key: o.key, title: o.title, text: o.hold, entry: false }] : [],
  )
  return [...entries, ...rest]
}

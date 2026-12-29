// The entries of the map menu. The bar of the selection shows the same acts as buttons. A port of the menu of the app.
import { projectOf } from './layout'
import type { PlanModel } from './mapModel'

// "Plan N together" takes at most this many items.
export const MAX_TOGETHER = 20

export type MapAct =
  | { do: 'open' | 'plan' | 'ship' | 'oneSession' | 'pin' | 'blocker'; key: string }
  | { do: 'tracker'; url: string }
  | { do: 'queue' | 'planTogether' | 'shipInOrder' | 'chain' | 'copy'; keys: string[] }
  // `from` waits for `to`.
  | { do: 'unlink'; from: string; to: string }
  | { do: 'clear' }

export type MapEntry = { label: string; act: MapAct; disabled?: boolean; risk?: boolean } | 'separator'

export type MenuFacts = {
  model: PlanModel
  selection: string[] // in map order
  write: boolean // the browser can write
  queued: ReadonlySet<string>
}

// The keys of other projects in a selection of many items stay out of the commands.
export function ownKeys(model: PlanModel, selection: string[]): { own: string[]; note: string } {
  const own = selection.filter((k) => !model.isOutside(k) && model.items.get(k)?.state !== 'done')
  const others = selection.filter((k) => model.isOutside(k))
  if (!others.length) return { own, note: '' }
  const names = [...new Set(others.map(projectOf))].sort().join(', ')
  return { own, note: ` (${others.length} of ${names} ${others.length === 1 ? 'is' : 'are'} left out)` }
}

// The links between an item of another project and the items of this one.
export function links(model: PlanModel, key: string): { from: string; to: string }[] {
  return [
    ...model.blockers(key).map((to) => ({ from: key, to })),
    ...model.dependents(key).map((from) => ({ from, to: key })),
  ]
}

function oneEntries({ model, write, queued }: MenuFacts, key: string): MapEntry[] {
  const url = model.items.get(key)?.url
  const open: MapEntry[] = [{ label: 'Open the item', act: { do: 'open', key } }]
  if (url) open.push({ label: 'Open in the tracker', act: { do: 'tracker', url } })
  const chain: MapEntry = { label: 'Select its chain', act: { do: 'chain', keys: [key] } }
  const copy: MapEntry = { label: 'Copy the key', act: { do: 'copy', keys: [key] } }
  if (model.isOutside(key)) {
    const all = links(model, key)
    const unlink = write
      ? all.map(
          ({ from, to }): MapEntry => ({
            label: all.length === 1 ? 'Remove the link' : `Remove the link to ${from === key ? to : from}`,
            act: { do: 'unlink', from, to },
            risk: true,
          }),
        )
      : []
    return [...open, 'separator', chain, ...unlink, copy]
  }
  if (!write || model.items.get(key)?.state === 'done') return [...open, 'separator', chain, copy]
  return [
    { label: 'Plan', act: { do: 'plan', key } },
    { label: 'Ship', act: { do: 'ship', key } },
    { label: 'One session…', act: { do: 'oneSession', key } },
    'separator',
    ...open,
    { label: 'Add to queue', act: { do: 'queue', keys: [key] }, disabled: queued.has(key) },
    { label: 'Pin first', act: { do: 'pin', key } },
    'separator',
    { label: 'Add a blocker…', act: { do: 'blocker', key } },
    chain,
    copy,
  ]
}

function manyEntries({ model, selection, write, queued }: MenuFacts): MapEntry[] {
  const { own, note } = ownKeys(model, selection)
  const n = own.length
  const fresh = own.filter((k) => !queued.has(k))
  const writes: MapEntry[] = [
    {
      label: `Plan ${n} together${note}`,
      act: { do: 'planTogether', keys: own },
      disabled: n < 2 || n > MAX_TOGETHER,
    },
    { label: `Ship ${n} in map order${note}`, act: { do: 'shipInOrder', keys: own }, disabled: !n },
    {
      label: fresh.length || !n ? `Add ${fresh.length} to the queue` : `Add to queue (all ${n} are in it)`,
      act: { do: 'queue', keys: fresh },
      disabled: !fresh.length,
    },
  ]
  if (own[0]) writes.push({ label: 'Pin first', act: { do: 'pin', key: own[0] } })
  return [
    ...(write ? [...writes, 'separator' as const] : []),
    { label: 'Select their chains', act: { do: 'chain', keys: selection } },
    { label: 'Copy the keys', act: { do: 'copy', keys: selection } },
    { label: 'Clear', act: { do: 'clear' } },
  ]
}

export function menuEntries(facts: MenuFacts): MapEntry[] {
  const [first, second] = facts.selection
  if (first === undefined) return []
  return second === undefined ? oneEntries(facts, first) : manyEntries(facts)
}

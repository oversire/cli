// Copy of menuKeys and tabListKeys of arbor/web/src/workbench/roving.ts, with the step as a pure function.
// The tabs here are links, so an arrow moves the focus only. Enter opens the tab.
import { useLayoutEffect, useRef } from 'preact/hooks'

// The index that a key moves to from at, else undefined. An entry that is off is skipped.
export function nextIndex(key: string, at: number, off: boolean[], axis: 'x' | 'y'): number | undefined {
  const [back, forth] = axis === 'x' ? ['ArrowLeft', 'ArrowRight'] : ['ArrowUp', 'ArrowDown']
  const by = key === forth || key === 'Home' ? 1 : key === back || key === 'End' ? -1 : 0
  if (!by) return undefined
  let i = key === 'Home' ? 0 : key === 'End' ? off.length - 1 : at + by
  while (off[i]) i += by
  return i >= 0 && i < off.length ? i : undefined
}

// The block that a key moves to from at. Left, Right, Home and End stay in the lane. Up and Down go to
// the next lane with blocks, to the block that is nearest in time. The blocks are in the order of lane, start.
export function nextBlock(
  key: string,
  blocks: { row: number; left: number; width: number }[],
  at: number,
): number | undefined {
  const here = blocks[at]
  if (!here) return undefined
  const lane = blocks.flatMap((b, i) => (b.row === here.row ? [i] : []))
  const to = nextIndex(
    key,
    lane.indexOf(at),
    lane.map(() => false),
    'x',
  )
  if (to !== undefined) return lane[to]
  const by = key === 'ArrowDown' ? 1 : key === 'ArrowUp' ? -1 : 0
  const rows = [...new Set(blocks.map((b) => b.row))]
  const row = by ? rows[rows.indexOf(here.row) + by] : undefined
  const center = (b: { left: number; width: number }) => b.left + b.width / 2
  const far = (i: number) => Math.abs(center(blocks[i] ?? here) - center(here))
  return blocks.flatMap((b, i) => (b.row === row ? [i] : [])).sort((a, b) => far(a) - far(b))[0]
}

function move(e: KeyboardEvent, items: HTMLElement[], axis: 'x' | 'y'): void {
  const at = items.indexOf(document.activeElement as HTMLElement)
  if (at < 0 || e.altKey || e.ctrlKey || e.metaKey) return
  const off = items.map((i) => i.matches(':disabled'))
  const next = items[nextIndex(e.key, at, off, axis) ?? -1]
  if (!next) return
  e.preventDefault()
  next.focus()
}

// Up and Down move the focus to the next of the items. Home and End go to the ends.
export function listKeys(e: KeyboardEvent, items: HTMLElement[]): void {
  move(e, items, 'y')
}

// Left and Right move between the links of a tab row.
export function tabListKeys(e: KeyboardEvent): void {
  move(e, [...(e.currentTarget as HTMLElement).querySelectorAll<HTMLElement>('a')], 'x')
}

export function menuKeys(e: KeyboardEvent): void {
  listKeys(e, [...(e.currentTarget as HTMLElement).querySelectorAll<HTMLElement>('[role=menuitem]')])
}

const heading = () => document.querySelector<HTMLElement>('.sheet h1')

// A live update can move or remove the element that has the focus. The focus then stays on the element,
// else it goes to the unit at the same place, else to the title of the page. A unit is a row or a block,
// and target is the element in the unit that takes the focus.
export function useKeptFocus<T extends HTMLElement>(unit: string, target?: string) {
  const ref = useRef<T>(null)
  const held = useRef<{ el: HTMLElement; at: number } | undefined>(undefined)
  // Read before the DOM changes. While the user moves the focus, the browser shows it on the body, and a
  // render at that time must not take it back.
  const had = ref.current?.contains(document.activeElement)
  useLayoutEffect(() => {
    const was = held.current
    if (!had || !was || !ref.current || document.activeElement !== document.body) return
    const units = [...ref.current.querySelectorAll<HTMLElement>(unit)]
    const near = units[Math.min(was.at, units.length - 1)]
    const next = target ? near?.querySelector<HTMLElement>(target) : near
    const to = was.el.isConnected ? was.el : (next ?? heading())
    to?.focus({ preventScroll: true })
  })
  // The list goes away with its last row.
  useLayoutEffect(
    () => () => {
      if (!held.current) return
      queueMicrotask(() => {
        if (document.activeElement === document.body) heading()?.focus({ preventScroll: true })
      })
    },
    [],
  )
  return {
    ref,
    onfocusin: (e: FocusEvent) => {
      const el = e.target as HTMLElement
      const at = [...(ref.current?.querySelectorAll(unit) ?? [])].findIndex((u) => u.contains(el))
      held.current = { el, at: Math.max(0, at) }
    },
    // A removed element also loses the focus. Forget it only when the user left it.
    onfocusout: (e: FocusEvent) => {
      const el = e.target as HTMLElement
      queueMicrotask(() => {
        if (el.isConnected && held.current?.el === el && !ref.current?.contains(document.activeElement))
          held.current = undefined
      })
    },
  }
}

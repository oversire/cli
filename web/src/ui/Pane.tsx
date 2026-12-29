import type { ComponentChildren } from 'preact'
import { useState } from 'preact/hooks'
import type { RouteProps, SlotTab } from '../shell/registry'

// The scroll box of a page with a fixed head. It draws a line at its top when the head hides rows.
export function Pane({ class: more, children }: { class?: string; children: ComponentChildren }) {
  const [scrolled, setScrolled] = useState(false)
  return (
    <div
      class={['pane', more, scrolled && 'scrolled'].filter(Boolean).join(' ')}
      onScroll={(e) => setScrolled(e.currentTarget.scrollTop > 0)}
    >
      {children}
    </div>
  )
}

// The tab of a page. A tab with a filter row or a map draws its own pane.
export function TabView({ tab, ...props }: RouteProps & { tab: SlotTab }) {
  const view = <tab.view {...props} />
  return tab.ownPane ? view : <Pane>{view}</Pane>
}

// The element that scrolls now: the sheet, the pane of the page or the map in the pane.
export function scrollBox(): HTMLElement | null {
  const sheet = document.querySelector<HTMLElement>('.sheet')
  const pane = sheet?.querySelector<HTMLElement>('.pane')
  if (!sheet || !pane || getComputedStyle(sheet).overflowY !== 'hidden') return sheet
  return pane.querySelector<HTMLElement>('.plan-map') ?? pane
}

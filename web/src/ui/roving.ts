// Copy of menuKeys of arbor/web/src/workbench/roving.ts, with the list part as a function of its own.

// Arrow keys move the focus to the next of the items. Home and End go to the ends.
export function listKeys(e: KeyboardEvent, items: HTMLElement[]): void {
  const at = items.indexOf(document.activeElement as HTMLElement)
  if (at < 0) return
  const by = e.key === 'ArrowDown' ? 1 : e.key === 'ArrowUp' ? -1 : 0
  const next = e.key === 'Home' ? items[0] : e.key === 'End' ? items[items.length - 1] : items[at + by]
  if (!next) return
  e.preventDefault()
  next.focus()
}

export function menuKeys(e: KeyboardEvent): void {
  listKeys(e, [...(e.currentTarget as HTMLElement).querySelectorAll<HTMLElement>('[role=menuitem]')])
}

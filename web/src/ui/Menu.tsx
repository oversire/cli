import { signal } from '@preact/signals'
import { cloneElement, type JSX, type TargetedMouseEvent, type VNode } from 'preact'
import { useEffect, useLayoutEffect, useRef } from 'preact/hooks'
import type { MenuItem } from '../shell/registry'
import { Icon } from './Icon'
import { menuKeys } from './roving'

export type { MenuItem }

type Anchor = HTMLElement | { x: number; y: number }

// back gets the focus when the menu closes: the anchor, or for a point the element of before.
const open = signal<{ anchor: Anchor; items: MenuItem[]; back: HTMLElement } | undefined>(undefined)

export function openMenu(anchor: Anchor, items: MenuItem[]): void {
  const back = anchor instanceof HTMLElement ? anchor : (document.activeElement as HTMLElement)
  open.value = { anchor, items, back }
}

function close(): void {
  const back = open.peek()?.back
  open.value = undefined
  back?.focus()
}

// Below the anchor, or above it when there is no room. It stays in the window.
function place(menu: HTMLElement, anchor: Anchor): void {
  const rect = anchor instanceof HTMLElement ? anchor.getBoundingClientRect() : undefined
  const { offsetWidth: w, offsetHeight: h } = menu
  const x = rect ? rect.right - w : (anchor as { x: number }).x
  let y = rect ? rect.bottom + 6 : (anchor as { y: number }).y
  if (y + h > innerHeight) y = (rect ? rect.top - 6 : y) - h
  menu.style.left = `${Math.max(8, Math.min(x, innerWidth - w - 8))}px`
  menu.style.top = `${Math.max(8, y)}px`
}

type MenuProps = { trigger: VNode<JSX.IntrinsicElements['button']>; items: MenuItem[] }

// A button that opens a menu. In a row, the menu key and a right click on the row open it too.
export function Menu({ trigger, items }: MenuProps) {
  const ref = useRef<HTMLSpanElement>(null)
  const latest = useRef(items)
  latest.current = items
  useEffect(() => {
    const row = ref.current?.closest<HTMLElement>('.row, .grid tr')
    if (!row) return
    const context = (e: MouseEvent) => {
      e.preventDefault()
      if (!row.contains(document.activeElement)) row.querySelector<HTMLElement>('.lk')?.focus()
      openMenu({ x: e.clientX, y: e.clientY }, latest.current)
    }
    // A Mac browser sends no contextmenu event for these keys.
    const key = (e: KeyboardEvent) => {
      if (e.key !== 'ContextMenu' && !(e.shiftKey && e.key === 'F10')) return
      e.preventDefault()
      const at = (e.target as HTMLElement).getBoundingClientRect()
      openMenu({ x: at.left, y: at.bottom }, latest.current)
    }
    row.addEventListener('contextmenu', context)
    row.addEventListener('keydown', key)
    return () => {
      row.removeEventListener('contextmenu', context)
      row.removeEventListener('keydown', key)
    }
  }, [])
  const anchor = open.value?.anchor
  return (
    <span ref={ref} class="menuwrap">
      {cloneElement(trigger, {
        'aria-haspopup': 'menu',
        'aria-expanded': anchor !== undefined && anchor === ref.current?.firstElementChild,
        onClick: (e: TargetedMouseEvent<HTMLButtonElement>) => openMenu(e.currentTarget, items),
      })}
    </span>
  )
}

export function MenuHost() {
  const shown = open.value
  const ref = useRef<HTMLDivElement>(null)

  useLayoutEffect(() => {
    const menu = ref.current
    if (!shown || !menu) return
    place(menu, shown.anchor)
    menu.querySelector<HTMLElement>('[role=menuitem]')?.focus()
  }, [shown])

  useEffect(() => {
    if (!shown) return
    const outside = (e: PointerEvent) => {
      if (!ref.current?.contains(e.target as Node)) open.value = undefined
    }
    addEventListener('pointerdown', outside, true)
    return () => removeEventListener('pointerdown', outside, true)
  }, [shown])

  if (!shown) return null
  return (
    <div
      ref={ref}
      class="pop menu float"
      role="menu"
      tabIndex={-1}
      onKeyDown={(e) => {
        if (e.key === 'Escape' || e.key === 'Tab') {
          e.preventDefault()
          e.stopPropagation()
          close()
        } else menuKeys(e)
      }}
    >
      {shown.items.map((item, i) =>
        item === 'separator' ? (
          <hr key={i} />
        ) : (
          <button
            key={item.label}
            type="button"
            role="menuitem"
            class={item.risk ? 'mi risk' : 'mi'}
            aria-disabled={item.disabled}
            onClick={() => {
              if (item.disabled) return
              close()
              item.run()
            }}
          >
            {item.icon && <Icon name={item.icon} />}
            <span>{item.label}</span>
            {item.keys && <kbd>{item.keys}</kbd>}
          </button>
        ),
      )}
    </div>
  )
}

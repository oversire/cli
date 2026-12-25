import type { ComponentChildren } from 'preact'

export function Count({ children }: { children: ComponentChildren }) {
  return <span class="count">{children}</span>
}

import type { ComponentChildren } from 'preact'
import { StatusGlyph, type StatusKind } from './StatusGlyph'

export type { StatusKind }

type Props = { state: StatusKind; class?: string; children: ComponentChildren }

// A state: a shape, a color and a word.
export function Status({ state, class: more, children }: Props) {
  return (
    <span class={more ? `st ${state} ${more}` : `st ${state}`}>
      <StatusGlyph state={state} />
      <span>{children}</span>
    </span>
  )
}

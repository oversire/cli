import type { ComponentChildren } from 'preact'
import { StatusGlyph, type StatusKind } from './StatusGlyph'

export type { StatusKind }

// A state: a shape, a color and a word.
export function Status({ state, children }: { state: StatusKind; children: ComponentChildren }) {
  return (
    <span class={`st ${state}`}>
      <StatusGlyph state={state} />
      <span>{children}</span>
    </span>
  )
}

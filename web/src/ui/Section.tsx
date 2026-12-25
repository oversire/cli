import type { ComponentChildren } from 'preact'
import { useId } from 'preact/hooks'

type Props = { title: string; count?: number; end?: ComponentChildren; children: ComponentChildren }

export function Section({ title, count, end, children }: Props) {
  const id = useId()
  return (
    <section aria-labelledby={id}>
      <div class="sec">
        <h2 id={id}>{title}</h2>
        {count !== undefined && <span class="count">{count}</span>}
        <span class="grow" />
        {end}
      </div>
      {children}
    </section>
  )
}

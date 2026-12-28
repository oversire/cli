import type { ComponentChildren } from 'preact'
import { useId } from 'preact/hooks'

type Props = {
  title: string
  mark?: ComponentChildren // next to the title
  count?: number
  end?: ComponentChildren
  children: ComponentChildren
}

export function Section({ title, mark, count, end, children }: Props) {
  const id = useId()
  return (
    <section aria-labelledby={id}>
      <div class="sec">
        <h2 id={id}>{title}</h2>
        {mark}
        {count !== undefined && <span class="count">{count}</span>}
        <span class="grow" />
        {end}
      </div>
      {children}
    </section>
  )
}

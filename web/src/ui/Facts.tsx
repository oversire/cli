import type { ComponentChildren } from 'preact'

// Terms and their values.
export function Facts({ items }: { items: { term: string; value: ComponentChildren }[] }) {
  return (
    <dl class="facts">
      {items.map((i) => (
        <div key={i.term}>
          <dt>{i.term}</dt>
          <dd>{i.value}</dd>
        </div>
      ))}
    </dl>
  )
}

// The parts of the Usage, Time and Timeline tabs.
import type { ComponentChildren, JSX } from 'preact'
import type { Series } from '../../ui/Charts'

type CardProps = { title: string; legend?: ComponentChildren; children: ComponentChildren }

// A card is the box of the tooltips of its charts.
export function Card({ title, legend, children }: CardProps) {
  return (
    <section class="ep-card ch-box">
      <div class="ep-card-h">
        <h2>{title}</h2>
        {legend}
      </div>
      {children}
    </section>
  )
}

export type Tile = { value: ComponentChildren; label: string; warn?: boolean }

export function Tiles({ items }: { items: Tile[] }) {
  return (
    <div class="ep-tiles">
      {items.map((t) => (
        <div key={t.label} class={t.warn ? 'ep-tile warn' : 'ep-tile'}>
          <b>{t.value}</b>
          <span class="s m">{t.label}</span>
        </div>
      ))}
    </div>
  )
}

export type Part = { value: number; series: Series; text: string }

type SplitProps = {
  name: string
  parts: Part[]
  max: number // the value of a bar as wide as its row
  mark(label: string): JSX.IntrinsicElements['span']
  bare?: boolean // no text on the parts
}

// One bar of parts. It is one mark: its name says each part.
export function Split({ name, parts, max, mark, bare }: SplitProps) {
  const shown = parts.filter((p) => p.value > 0)
  const total = shown.reduce((sum, p) => sum + p.value, 0)
  if (!total) return null
  const share = total / (max || total)
  return (
    <span
      class={share < 0.08 ? 'ep-split tiny' : 'ep-split'}
      style={{ width: `${share * 100}%` }}
      {...mark(`${name}: ${shown.map((p) => p.text).join(', ')}`)}
    >
      {shown.map((p) => (
        <i
          key={p.series.name}
          class={`ch-p${p.series.pattern}`}
          style={{ '--c': p.series.color, flexGrow: p.value / total }}
        >
          {!bare && (p.value / total) * share > 0.13 && <span>{p.text}</span>}
        </i>
      ))}
    </span>
  )
}

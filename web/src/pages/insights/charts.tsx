import type { ComponentChildren, JSX } from 'preact'
import { useId, useState } from 'preact/hooks'
import { Link } from '../../ui/Link'
import { nextIndex } from '../../ui/roving'
import { Switch } from '../../ui/Switch'

// The charts of Insights, in SVG. Each chart is one Tab stop: the arrows move from bar to bar, and the
// value of the bar goes to a live region. Its "Table" switch shows the same numbers as text.

export function Table({ head, rows }: { head: string[]; rows: ComponentChildren[][] }) {
  return (
    <div class="tbl">
      <table>
        <thead>
          <tr>
            {head.map((h) => (
              <th key={h} scope="col">
                {h}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((r, n) => (
            <tr key={n}>
              {r.map((c, i) => (
                <td key={i}>{c}</td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

type ChartProps = {
  title: string
  end?: ComponentChildren
  status: string
  table: { head: string[]; rows: ComponentChildren[][] }
  children: ComponentChildren
}

function Chart({ title, end, status, table, children }: ChartProps) {
  const [asTable, setAsTable] = useState(false)
  return (
    <section class="chart">
      <div class="sec">
        <h2>{title}</h2>
        <span class="grow" />
        {end}
        <Switch label="Table" checked={asTable} onChange={setAsTable} />
      </div>
      {asTable ? (
        <Table {...table} />
      ) : (
        <>
          <div class="value s m" role="status">
            {status}
          </div>
          {children}
        </>
      )}
    </section>
  )
}

// The bar that the chart reads: the one that the user picked, else the largest one.
function useBars(values: number[]) {
  const [picked, pick] = useState<number>()
  const on = picked !== undefined && picked < values.length ? picked : values.indexOf(Math.max(0, ...values))
  const bar = (n: number, label: string): JSX.IntrinsicElements['g'] => ({
    class: n === on ? 'b on' : 'b',
    // SVG attribute names keep their case: `tabIndex` does nothing here.
    tabindex: n === on ? 0 : -1,
    role: 'img',
    'aria-label': label,
    onFocus: () => pick(n),
    onPointerEnter: () => pick(n),
    onKeyDown: (e) => {
      const to = nextIndex(
        e.key,
        n,
        values.map(() => false),
        'x',
      )
      if (to === undefined) return
      e.preventDefault()
      ;(e.currentTarget.parentElement?.children[to] as SVGElement | undefined)?.focus()
    },
  })
  return { on, bar }
}

const pc = (x: number) => `${x}%`

// A round number at or above the largest value, for the top line.
function top(max: number): number {
  const step = 10 ** Math.floor(Math.log10(max || 1))
  return [1, 2, 2.5, 5, 10].map((k) => k * step).find((t) => t >= max) ?? max
}

function Axis({ first, last }: { first?: string | undefined; last?: string | undefined }) {
  return (
    <div class="f axis s m">
      <span class="grow">{first}</span>
      <span>{last}</span>
    </div>
  )
}

// `when` is the words for the day in the sentence of a bar, else "on <label>".
export type Day = { key: string; label: string; value: number; before?: number; when?: string }

type DayBarsProps = {
  title: string
  column: string // the head of the value column of the table
  days: Day[]
  text(value: number): string // "127 minutes"
  format(value: number): string
  beforeNote?: string // what the outline bars are
}

export function DayBars({ title, column, days, text, format, beforeNote }: DayBarsProps) {
  const { on, bar } = useBars(days.map((d) => d.value))
  const max = top(Math.max(0, ...days.flatMap((d) => [d.value, beforeNote ? (d.before ?? 0) : 0])))
  const w = 100 / Math.max(1, days.length)
  const say = (d: Day) =>
    `${text(d.value)} ${d.when ?? `on ${d.label}`}${beforeNote ? `, ${format(d.before ?? 0)} before` : ''}`
  const here = days[on]
  return (
    <Chart
      title={title}
      status={here ? say(here) : ''}
      table={{
        head: beforeNote ? ['Day', column, 'Before'] : ['Day', column],
        rows: days.map((d) => [d.label, format(d.value), ...(beforeNote ? [format(d.before ?? 0)] : [])]),
      }}
    >
      <div class="s m axis">{format(max)}</div>
      {/* biome-ignore lint/a11y/useSemanticElements: SVG has no fieldset */}
      <svg class="plot" width="100%" height="170" aria-label={title} role="group">
        <g>
          {days.map((d, n) => (
            <g key={d.key} {...bar(n, say(d))}>
              <rect class="hit" x={pc(n * w)} width={pc(w)} height="100%" />
              {beforeNote && (
                <rect
                  class="before"
                  x={pc((n + 0.08) * w)}
                  width={pc(0.3 * w)}
                  y={pc(100 - ((d.before ?? 0) / max) * 100)}
                  height={pc(((d.before ?? 0) / max) * 100)}
                />
              )}
              <rect
                class="val"
                rx="3"
                x={pc((n + (beforeNote ? 0.42 : 0.1)) * w)}
                width={pc((beforeNote ? 0.5 : 0.8) * w)}
                y={pc(100 - (d.value / max) * 100)}
                height={pc((d.value / max) * 100)}
              />
            </g>
          ))}
        </g>
      </svg>
      <Axis first={days[0]?.label} last={days.at(-1)?.label} />
      {beforeNote && <p class="s m">{beforeNote}</p>}
    </Chart>
  )
}

export type Series = { name: string; color: string; pattern: number }

// The marks over the color of a series, so that color is not the only signal.
const MARKS = [
  '',
  'M-2 2L2-2M0 8L8 0M6 10L10 6',
  'M2 2h2v2H2zM6 6h2v2H6z',
  'M0 4h8',
  'M4 0v8',
  'M0 4h8M4 0v8',
]

function Patterns({ id }: { id: string }) {
  return (
    <defs>
      {MARKS.map((d, n) => (
        <pattern key={d} id={`${id}-${n}`} width="8" height="8" patternUnits="userSpaceOnUse">
          <path class="mark" d={d} />
        </pattern>
      ))}
    </defs>
  )
}

function Legend({ id, series }: { id: string; series: Series[] }) {
  return (
    <ul class="legend s">
      {series.map((s) => (
        <li key={s.name}>
          <svg width="12" height="12" aria-hidden="true">
            <rect width="12" height="12" rx="3" fill={s.color} />
            <rect width="12" height="12" rx="3" fill={`url(#${id}-${s.pattern})`} />
          </svg>
          {s.name}
        </li>
      ))}
    </ul>
  )
}

type StackedProps = {
  title: string
  end?: ComponentChildren
  series: Series[]
  days: { key: string; label: string; parts: number[] }[]
  format(value: number): string
}

export function StackedBars({ title, end, series, days, format }: StackedProps) {
  const id = useId()
  const sum = (parts: number[]) => parts.reduce((a, b) => a + b, 0)
  const { on, bar } = useBars(days.map((d) => sum(d.parts)))
  const max = top(Math.max(0, ...days.map((d) => sum(d.parts))))
  const w = 100 / Math.max(1, days.length)
  const say = (d: StackedProps['days'][number]) => {
    const parts = series.flatMap((s, i) => (d.parts[i] ? [`${s.name} ${format(d.parts[i])}`] : []))
    return `${d.label}: ${format(sum(d.parts))}${parts.length ? `. ${parts.join(', ')}` : ''}`
  }
  const here = days[on]
  return (
    <Chart
      title={title}
      end={end}
      status={here ? say(here) : ''}
      table={{
        head: ['Day', ...series.map((s) => s.name), 'Total'],
        rows: days.map((d) => [d.label, ...d.parts.map(format), format(sum(d.parts))]),
      }}
    >
      <div class="s m axis">{format(max)}</div>
      {/* biome-ignore lint/a11y/useSemanticElements: SVG has no fieldset */}
      <svg class="plot" width="100%" height="170" aria-label={title} role="group">
        <Patterns id={id} />
        <g>
          {days.map((d, n) => {
            let under = 0
            return (
              <g key={d.key} {...bar(n, say(d))}>
                <rect class="hit" x={pc(n * w)} width={pc(w)} height="100%" />
                {series.map((s, i) => {
                  const h = ((d.parts[i] ?? 0) / max) * 100
                  under += h
                  const at = { x: pc((n + 0.1) * w), width: pc(0.8 * w), y: pc(100 - under), height: pc(h) }
                  return (
                    <g key={s.name}>
                      <rect {...at} fill={s.color} />
                      <rect {...at} fill={`url(#${id}-${s.pattern})`} />
                    </g>
                  )
                })}
              </g>
            )
          })}
        </g>
      </svg>
      <Axis first={days[0]?.label} last={days.at(-1)?.label} />
      <Legend id={id} series={series} />
    </Chart>
  )
}

const hour = (h: number) => `${String(h).padStart(2, '0')}:00`

// One cell for each hour of the day. A darker cell has more.
export function HourCells({
  title,
  values,
  text,
}: {
  title: string
  values: number[]
  text(v: number): string
}) {
  const { on, bar } = useBars(values)
  const max = Math.max(1, ...values)
  const w = 100 / values.length
  const say = (v: number, h: number) => `${hour(h)}: ${text(v)}`
  return (
    <Chart
      title={title}
      status={say(values[on] ?? 0, Math.max(0, on))}
      table={{ head: ['Hour', 'Requests'], rows: values.map((v, h) => [hour(h), v]) }}
    >
      {/* biome-ignore lint/a11y/useSemanticElements: SVG has no fieldset */}
      <svg class="plot cells" width="100%" height="34" aria-label={title} role="group">
        <g>
          {values.map((v, h) => (
            <g key={h} {...bar(h, say(v, h))}>
              <rect class="hit" x={pc(h * w)} width={pc(w)} height="100%" />
              <rect
                class="cell"
                rx="3"
                x={pc((h + 0.08) * w)}
                width={pc(0.84 * w)}
                height="100%"
                fill-opacity={v ? 0.15 + (0.85 * v) / max : 0}
              />
            </g>
          ))}
        </g>
      </svg>
      <Axis first={hour(0)} last={hour(values.length - 1)} />
    </Chart>
  )
}

export type HBar = { key: string; label: string; value: number; text: string; to?: string; note?: string }

// Horizontal bars. Each row shows its value as text, so it needs no table.
export function HBars({ label, rows }: { label: string; rows: HBar[] }) {
  const max = Math.max(...rows.map((r) => r.value), 1)
  return (
    <ul class="hbars" aria-label={label}>
      {rows.map((r) => (
        <li key={r.key}>
          <span class="name cut">
            {r.to ? <Link to={r.to}>{r.label}</Link> : r.label}
            {r.note && <span class="s m"> {r.note}</span>}
          </span>
          <span class="bar" aria-hidden="true">
            <i style={{ width: pc((r.value / max) * 100) }} />
          </span>
          <span class="s m num">{r.text}</span>
        </li>
      ))}
    </ul>
  )
}

// A small line of one value of each day, for a number that stands next to it. A day with no value has no point.
export function Spark({ values, label }: { values: (number | null)[]; label: string }) {
  const known = values.flatMap((v, n) => (v === null ? [] : [{ v, n }]))
  if (known.length < 2) return null
  const min = Math.min(...known.map((p) => p.v))
  const spread = Math.max(...known.map((p) => p.v)) - min || 1
  const points = known
    .map((p) => `${(p.n / (values.length - 1)) * 68 + 2},${18 - ((p.v - min) / spread) * 16}`)
    .join(' ')
  return (
    <svg class="spark" width="72" height="20" role="img" aria-label={label}>
      <polyline points={points} />
    </svg>
  )
}

import type { ComponentChildren, RefObject } from 'preact'
import { useId, useLayoutEffect, useState } from 'preact/hooks'
import { Link } from './Link'
import { nextIndex, useKeptFocus } from './roving'
import { Switch } from './Switch'

// The shared charts. The marks of a chart are one Tab stop (useMarks). A chart of Insights also tells the
// value in a live region, and its "Table" switch shows the same numbers as text.

export function Table({ head, rows }: { head: string[]; rows: ComponentChildren[][] }) {
  return (
    <div class="ch-tbl">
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
    <section class="ch-chart">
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
          <div class="ch-value s m" role="status">
            {status}
          </div>
          {children}
        </>
      )}
    </section>
  )
}

type Tip = { text: string; x: number; y: number }

// The marks of one chart are one Tab stop: the arrows move from mark to mark, Home and End go to the ends.
// `on` is the mark that the user picked, else the largest one. A chart with no text line for its values
// draws `tip` in its box, an element with the class "ch-box". The tip is near the part with `data-anchor`.
export function useMarks(values: number[]) {
  const id = useId()
  const [picked, pick] = useState<number>()
  const [tip, setTip] = useState<Tip>()
  const on = picked !== undefined && picked < values.length ? picked : values.indexOf(Math.max(0, ...values))
  const show = (el: Element, n: number, text: string) => {
    pick(n)
    const box = el.closest('.ch-box')?.getBoundingClientRect()
    if (!box?.width) return
    const at = (el.querySelector('[data-anchor]') ?? el).getBoundingClientRect()
    const x = ((at.left + at.width / 2 - box.left) / box.width) * 100
    setTip({ text, x: Math.min(100, Math.max(0, x)), y: at.top - box.top })
  }
  const mark = (n: number, label: string) => ({
    'data-mark': `${id}-${n}`,
    'data-on': n === on || undefined,
    // SVG attribute names keep their case: `tabIndex` does nothing here.
    tabindex: n === on ? 0 : -1,
    role: 'img' as const,
    'aria-label': label,
    onFocus: (e: { currentTarget: Element }) => show(e.currentTarget, n, label),
    onPointerEnter: (e: { currentTarget: Element }) => show(e.currentTarget, n, label),
    onPointerLeave: () => setTip(undefined),
    onBlur: () => setTip(undefined),
    onKeyDown: (e: KeyboardEvent & { currentTarget: Element }) => {
      if (e.key === 'Escape' && e.currentTarget.closest('.ch-box')?.querySelector('.ch-tip')) {
        e.preventDefault()
        e.stopPropagation()
        setTip(undefined)
        return
      }
      const off = values.map(() => false)
      const to = nextIndex(e.key, n, off, 'x') ?? nextIndex(e.key, n, off, 'y')
      if (to === undefined) return
      e.preventDefault()
      document.querySelector<HTMLElement>(`[data-mark="${id}-${to}"]`)?.focus()
    },
  })
  return {
    on,
    mark,
    // The label of the mark says the same to a screen reader.
    tip: tip && (
      <span
        class={tip.y < 30 ? 'ch-tip under' : 'ch-tip'}
        aria-hidden="true"
        style={{ left: `${tip.x}%`, top: `${tip.y}px`, '--x': `${-tip.x}%` }}
      >
        {tip.text}
      </span>
    ),
  }
}

export type Marks = ReturnType<typeof useMarks>

// The width of the element in px, 0 before the first measure.
export function useWidth(ref: RefObject<Element | null>): number {
  const [width, set] = useState(0)
  useLayoutEffect(() => {
    const el = ref.current
    if (!el) return
    const seen = new ResizeObserver(([e]) => set(e?.contentRect.width ?? 0))
    seen.observe(el)
    return () => seen.disconnect()
  }, [])
  return width
}

const pc = (x: number) => `${x}%`

// A round number at or above the largest value, for the top line.
function top(max: number): number {
  const step = 10 ** Math.floor(Math.log10(max || 1))
  return [1, 2, 2.5, 5, 10].map((k) => k * step).find((t) => t >= max) ?? max
}

function Axis({ first, last }: { first?: string | undefined; last?: string | undefined }) {
  return (
    <div class="f ch-axis s m">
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
  const { on, mark } = useMarks(days.map((d) => d.value))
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
      <div class="s m ch-axis">{format(max)}</div>
      {/* biome-ignore lint/a11y/useSemanticElements: SVG has no fieldset */}
      <svg class="ch-plot" width="100%" height="170" aria-label={title} role="group">
        <g>
          {days.map((d, n) => (
            <g key={d.key} {...mark(n, say(d))}>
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

// The texture of `pattern` (0 to 5) goes over the color, so that color is not the only signal.
export type Series = { name: string; color: string; pattern: number }

export type Stack = { key: string; label: string; parts: number[] }

const sum = (parts: number[]) => parts.reduce((a, b) => a + b, 0)

export function stackText(series: Series[], day: Stack, format: (value: number) => string): string {
  const parts = series.flatMap((s, i) => (day.parts[i] ? [`${s.name} ${format(day.parts[i])}`] : []))
  return `${day.label}: ${format(sum(day.parts))}${parts.length ? `. ${parts.join(', ')}` : ''}`
}

// `extra` is the entries of a legend that are not a series, for example the marks of a chart.
export function Legend({ series, extra }: { series: Series[]; extra?: ComponentChildren }) {
  return (
    <ul class="ch-legend s">
      {series.map((s) => (
        <li key={s.name}>
          <i class={`ch-sw ch-p${s.pattern}`} style={{ '--c': s.color }} aria-hidden="true" />
          {s.name}
        </li>
      ))}
      {extra}
    </ul>
  )
}

// 4 to 6 grid lines at round values, from 0 to the largest value or above it.
function gridLines(max: number): number[] {
  const step = top((max || 1) / 5)
  return Array.from({ length: Math.ceil((max || 1) / step) + 1 }, (_, n) => n * step)
}

type ColumnsProps = {
  label: string
  series: Series[]
  days: Stack[]
  format(value: number): string
  marks: Marks // useMarks of the total of each day
}

// One stacked column for each day, over grid lines.
export function Columns({ label, series, days, format, marks }: ColumnsProps) {
  const keep = useKeptFocus<HTMLDivElement>('.ch-col')
  const width = useWidth(keep.ref)
  const totals = days.map((d) => sum(d.parts))
  const lines = gridLines(Math.max(0, ...totals))
  const max = lines.at(-1) ?? 1
  // Each day has its label when they have space, else each second one, each third one, and so on.
  const chars = Math.max(0, ...days.map((d) => d.label.length))
  const room = (width - 48) / Math.max(1, days.length)
  const step = width ? Math.max(1, Math.ceil((chars * 6 + 10) / room)) : 1
  const texts = totals.map(format)
  // The totals show when a column is as wide as its text.
  const tall = days.length <= 10 && (!width || Math.max(0, ...texts.map((t) => t.length)) * 6.2 <= room)
  return (
    // biome-ignore lint/a11y/useSemanticElements: a fieldset is for form fields
    <div
      class={step > 1 ? 'ch-box ch-cols thin' : 'ch-box ch-cols'}
      role="group"
      aria-label={label}
      {...keep}
    >
      <div class="ch-grid" aria-hidden="true">
        {lines.map((v) => (
          <i key={v} style={{ bottom: pc((v / max) * 100) }}>
            <span>{format(v)}</span>
          </i>
        ))}
      </div>
      <div class="ch-colset">
        {days.map((d, n) => (
          <div key={d.key} class="ch-col" {...marks.mark(n, stackText(series, d, format))}>
            <div class="ch-stack" data-anchor style={{ height: pc(((totals[n] ?? 0) / max) * 100) }}>
              {tall && <b>{texts[n]}</b>}
              {series.map((s, i) => {
                const part = d.parts[i]
                if (!part) return null
                const height = pc((part / (totals[n] || 1)) * 100)
                return <i key={s.name} class={`ch-p${s.pattern}`} style={{ '--c': s.color, height }} />
              })}
            </div>
            {(days.length - 1 - n) % step === 0 && <span class="ch-day">{d.label}</span>}
          </div>
        ))}
      </div>
      {marks.tip}
    </div>
  )
}

type StackedProps = {
  title: string
  end?: ComponentChildren
  series: Series[]
  days: Stack[]
  format(value: number): string
}

export function StackedBars({ title, end, series, days, format }: StackedProps) {
  const marks = useMarks(days.map((d) => sum(d.parts)))
  const here = days[marks.on]
  return (
    <Chart
      title={title}
      end={end}
      status={here ? stackText(series, here, format) : ''}
      table={{
        head: ['Day', ...series.map((s) => s.name), 'Total'],
        rows: days.map((d) => [d.label, ...d.parts.map(format), format(sum(d.parts))]),
      }}
    >
      {/* The text line tells the value, so there is no tip. */}
      <Columns
        label={title}
        series={series}
        days={days}
        format={format}
        marks={{ ...marks, tip: undefined }}
      />
      <Legend series={series} />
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
  const { on, mark } = useMarks(values)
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
      <svg class="ch-plot ch-cells" width="100%" height="34" aria-label={title} role="group">
        <g>
          {values.map((v, h) => (
            <g key={h} {...mark(h, say(v, h))}>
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
    <ul class="ch-hbars" aria-label={label}>
      {rows.map((r) => (
        <li key={r.key}>
          <span class="ch-name cut">
            {r.to ? <Link to={r.to}>{r.label}</Link> : r.label}
            {r.note && <span class="s m"> {r.note}</span>}
          </span>
          <span class="bar" aria-hidden="true">
            <i style={{ width: pc((r.value / max) * 100) }} />
          </span>
          <span class="s m ch-num">{r.text}</span>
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
    <svg class="ch-spark" width="72" height="20" role="img" aria-label={label}>
      <polyline points={points} />
    </svg>
  )
}

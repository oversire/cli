// The tab "Timeline" of an epic: the work of each parent item over time, and the list of the events.
import { useMemo, useRef, useState } from 'preact/hooks'
import type { EpicView } from '../../api/wire/work'
import { setQuery } from '../../shell/router'
import { Button } from '../../ui/Button'
import { Legend, type Series, useMarks, useWidth } from '../../ui/Charts'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Pane } from '../../ui/Pane'
import { Segmented } from '../../ui/Segmented'
import { StatusGlyph } from '../../ui/StatusGlyph'
import { grouped } from '../plan/layout'
import { withEpic } from './body'
import { useEvents } from './data'
import { clock, day, duration } from './model'
import { Card } from './parts'
import {
  type Lane,
  lanes,
  type MarkKind,
  type Placed,
  place,
  rows,
  type Scale,
  scale,
  TIMELINE_KINDS,
  type TimelineRow,
  ticks,
  type Who,
} from './timelineModel'

const ROW = 28
const TOP = 30
const WORK: Series[] = [{ name: 'Work in progress', color: 'var(--s1)', pattern: 0 }]

// Each kind of mark has its own shape, with a fixed size.
function Shape({ kind, x, y, n }: { kind: MarkKind; x: number; y: number; n: number }) {
  if (kind === 'merged')
    return (
      <>
        <circle class="merged" cx={x} cy={y} r="7.5" />
        {n > 1 && (
          <text class="n" x={x} y={y + 3.5} text-anchor="middle">
            {n}
          </text>
        )}
      </>
    )
  if (kind === 'fail') {
    const d = `M${x - 4.5} ${y - 4.5}l9 9m0-9-9 9`
    return (
      <>
        <path class="halo" d={d} />
        <path class="fail" d={d} />
      </>
    )
  }
  if (kind === 'you') return <path class="you" d={`M${x} ${y - 7}l7 12h-14z`} />
  return <path class="ask" d={`M${x} ${y - 6.5}l6.5 6.5-6.5 6.5-6.5-6.5z`} />
}

const Swatch = ({ kind, name }: { kind: MarkKind; name: string }) => (
  <li>
    <svg class="ep-shapes" width="14" height="14" viewBox="0 0 16 16" aria-hidden="true">
      <Shape kind={kind} x={8} y={8} n={1} />
    </svg>
    {name}
  </li>
)

const when = (at: number) => `${day(new Date(at).toISOString())}, ${clock(new Date(at).toISOString())}`

const MARKS: Record<MarkKind, (n: number) => string> = {
  merged: (n) => (n === 1 ? 'Merged' : `${n} merges`),
  fail: (n) => (n === 1 ? 'CI failed' : `${n} CI runs failed`),
  you: (n) => (n === 1 ? 'You' : `You, ${n} times`),
  ask: (n) => (n === 1 ? 'The agent asked you' : `The agent asked you ${n} times`),
}

function markText(lane: Lane, m: Placed): string {
  const others = m.items.filter((i) => i !== lane.key)
  const of = others.length ? ` (${others.join(', ')})` : ''
  return `${lane.key ?? lane.title}: ${MARKS[m.kind](m.n)}${of}, ${when(m.at)}`
}

function Lanes({ list, axis }: { list: Lane[]; axis: Scale }) {
  const box = useRef<HTMLDivElement>(null)
  const width = useWidth(box)
  const height = TOP + list.length * ROW
  const drawn = list.map((lane) => ({ lane, placed: place(lane.marks, axis, width) }))
  // The marks in the order of the drawing: the arrows move along a lane, then to the next one.
  const values = [
    ...drawn.flatMap((d) => [...d.lane.spans.map(() => 0), ...d.placed.map((m) => m.n)]),
    ...axis.gaps.map(() => 0),
  ]
  const marks = useMarks(values)
  let next = 0
  const x = (at: number) => axis.x(at) * width
  return (
    <Card
      title="Work of each parent item"
      legend={
        <Legend
          series={WORK}
          extra={
            <>
              <li>
                <span class="pass">
                  <StatusGlyph state="pass" />
                </span>
                Merged
              </li>
              <Swatch kind="fail" name="CI failed" />
              <Swatch kind="you" name="You" />
              <Swatch kind="ask" name="Asks you" />
            </>
          }
        />
      }
    >
      <div class="ep-tl">
        <ul class="ep-tl-l">
          {list.map((l) => (
            <li key={l.key ?? ''} title={l.title}>
              {l.key ? (
                <>
                  <span class="k">{l.key}</span>
                  <span class="cut">{l.title}</span>
                </>
              ) : (
                <span>{l.title}</span>
              )}
            </li>
          ))}
        </ul>
        <div ref={box} style={{ height: `${height}px` }}>
          {width > 0 && (
            // biome-ignore lint/a11y/useSemanticElements: an SVG has no fieldset
            <svg
              class="ep-shapes"
              width={width}
              height={height}
              role="group"
              aria-label="Work, merges and CI of each parent item over time"
            >
              {ticks(axis, width).map((t) => (
                // biome-ignore lint/a11y/noAriaHiddenOnFocusable: an SVG group takes no focus
                <g key={t.x} aria-hidden="true">
                  <path class={t.day ? 'grid day' : 'grid'} d={`M${t.x * width} 20V${height}`} />
                  <text
                    class={t.day ? 'day' : undefined}
                    x={t.x * width + 4}
                    y={14}
                    text-anchor={width - t.x * width < 40 ? 'end' : 'start'}
                  >
                    {t.label}
                  </text>
                </g>
              ))}
              {/* Below the lanes, so that a box hides no mark. The arrows reach the gaps last. */}
              {axis.gaps.map((g, i) => (
                <rect
                  key={g.x}
                  class="gap"
                  x={(g.x + g.w / 2) * width - 3}
                  y={20}
                  width={6}
                  height={height - 20}
                  {...marks.mark(values.length - axis.gaps.length + i, `Cut: ${duration(g.ms)} with no work`)}
                />
              ))}
              {drawn.map(({ lane, placed }, row) => {
                const y = TOP + row * ROW + ROW / 2
                return (
                  <g key={lane.key ?? ''}>
                    {row % 2 === 0 && <rect class="alt" x={0} y={y - ROW / 2} width={width} height={ROW} />}
                    {lane.spans.map((s) => (
                      <rect
                        key={s.from}
                        class="work"
                        x={x(s.from)}
                        y={y - 6}
                        width={Math.max(3, x(s.to) - x(s.from))}
                        height={12}
                        rx={4}
                        {...marks.mark(
                          next++,
                          `${lane.key ?? lane.title}: work in progress, ${when(s.from)} to ${when(s.to)}`,
                        )}
                      />
                    ))}
                    {placed.map((m) => (
                      <g key={`${m.kind} ${m.at}`} {...marks.mark(next++, markText(lane, m))}>
                        <rect class="pad" x={m.x - 8} y={y - 8} width={16} height={16} rx={4} />
                        <Shape kind={m.kind} x={m.x} y={y} n={m.n} />
                      </g>
                    ))}
                  </g>
                )
              })}
            </svg>
          )}
        </div>
      </div>
      {marks.tip}
    </Card>
  )
}

const CHIPS: [Who | '', string][] = [
  ['', 'All'],
  ['you', 'You'],
  ['agents', 'Agents'],
  ['git', 'Git'],
  ['ci', 'CI'],
  ['system', 'System'],
]

function EventRow({ row }: { row: TimelineRow }) {
  const [first, ...more] = row.items
  return (
    <tr>
      <td class="m">
        <time dateTime={row.at}>{clock(row.at)}</time>
      </td>
      <td>
        <span class={`st ${row.state}`}>
          <StatusGlyph state={row.state} />
          <span>{row.word}</span>
        </span>
      </td>
      <td class="what cut" title={row.text}>
        {row.text}
      </td>
      <td>
        {first && (
          <Link class="k" to={`item/${first}`}>
            {first}
          </Link>
        )}
        {more.length > 0 && <span class="count"> +{more.length}</span>}
      </td>
      <td class="m">{row.actor}</td>
    </tr>
  )
}

const FIRST = 60

function Events({ list }: { list: TimelineRow[] }) {
  const [count, setCount] = useState(FIRST)
  const days = grouped(list.slice(0, count), (r) => day(r.at))
  return (
    <>
      <table class="ep-plain ep-lines ep-events">
        <caption class="sr">Events, newest first</caption>
        <colgroup>
          <col style={{ width: '48px' }} />
          <col style={{ width: '112px' }} />
          <col />
          <col style={{ width: '148px' }} />
          <col style={{ width: '76px' }} />
        </colgroup>
        {[...days].map(([name, of]) => (
          <tbody key={name}>
            <tr class="day">
              <th colSpan={5} scope="colgroup">
                {name}
              </th>
            </tr>
            {of.map((r) => (
              <EventRow key={r.id} row={r} />
            ))}
          </tbody>
        ))}
      </table>
      {list.length > count && (
        <div>
          <Button small onClick={() => setCount(list.length)}>
            Show {list.length - count} more
          </Button>
        </div>
      )}
    </>
  )
}

export const Timeline = withEpic(function TimelineBody({ view, query }) {
  const events = useEvents(view, TIMELINE_KINDS.join())
  const data = events.data.value
  const read = useMemo(() => data && readEvents(data, view), [data, view])
  const who = CHIPS.find(([id]) => id === query.get('who'))?.[0] ?? ''
  const real = query.get('axis') === 'real'
  return (
    <>
      {read && (
        <div class="tools ep-chips">
          <fieldset class="chips">
            <legend class="sr">Show</legend>
            {CHIPS.map(([id, name]) => (
              <button
                key={id}
                type="button"
                class="chip"
                aria-pressed={who === id}
                onClick={() => setQuery({ who: id || undefined })}
              >
                {name}
                <span class="count">
                  {id ? read.rows.filter((r) => r.who === id).length : read.rows.length}
                </span>
              </button>
            ))}
          </fieldset>
          <span class="grow" />
          {read.cut.gaps.length > 0 && (
            <Segmented
              label="Time axis"
              value={real ? 'real' : 'cut'}
              options={[
                { value: 'cut', label: 'Cut empty time' },
                { value: 'real', label: 'Real time' },
              ]}
              onChange={(v) => setQuery({ axis: v === 'real' ? v : undefined })}
            />
          )}
        </div>
      )}
      <Pane class="ep-pane">
        <Loaded of={events} empty={(e) => (e.length ? undefined : 'No events.')}>
          {() =>
            read ? (
              <div class="ep-stack">
                {read.lanes.length > 0 && <Lanes list={read.lanes} axis={real ? read.real : read.cut} />}
                <Events key={who} list={who ? read.rows.filter((r) => r.who === who) : read.rows} />
              </div>
            ) : (
              <p />
            )
          }
        </Loaded>
      </Pane>
    </>
  )
})

function readEvents(data: Parameters<typeof rows>[0], view: EpicView) {
  const found = lanes(data, view.members, view.eventKey, Date.now())
  return {
    rows: rows(data, view.eventKey),
    lanes: found,
    cut: scale(found, true),
    real: scale(found, false),
  }
}

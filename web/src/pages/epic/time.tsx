// The tab "Time" of an epic: the agent time and the wall time, the agents at work and the waits.
import { useRef } from 'preact/hooks'
import type {
  AgentAtWork,
  AgentSpan,
  AgentTimeItem,
  AgentTimePage,
  AgentTimeSplit,
  AgentTimeWall,
} from '../../api/wire/agent-span'
import type { EpicView } from '../../api/wire/work'
import { setQuery } from '../../shell/router'
import { Legend, type Series, useMarks, useWidth } from '../../ui/Charts'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Pane } from '../../ui/Pane'
import { Segmented } from '../../ui/Segmented'
import { StatusGlyph } from '../../ui/StatusGlyph'
import { withEpic } from './body'
import { useTime } from './data'
import { clock, day, duration } from './model'
import { Card, Split, Tiles } from './parts'
import { type Scale, ticks } from './timelineModel'

const SPLIT: (Series & { id: keyof AgentTimeSplit })[] = [
  { id: 'model', name: 'Model', color: 'var(--s1)', pattern: 0 },
  { id: 'machine', name: 'Machine', color: 'var(--s2)', pattern: 1 },
  { id: 'remote', name: 'Remote', color: 'var(--s3)', pattern: 4 },
  { id: 'you', name: 'You', color: 'var(--s4)', pattern: 2 },
  { id: 'tool', name: 'Tools', color: 'var(--s5)', pattern: 3 },
]

const whole = (t: AgentTimeSplit) => SPLIT.reduce((sum, k) => sum + t[k.id], 0)
const parts = (t: AgentTimeSplit) =>
  SPLIT.map((k) => ({ value: t[k.id], series: k, text: `${k.name} ${duration(t[k.id])}` }))

function Figures({ page, wall }: { page: AgentTimePage; wall: AgentTimeWall | undefined }) {
  const total = whole(page.total)
  if (wall)
    return (
      <Tiles
        items={[
          { value: duration(wall.wallMs), label: 'with an agent at work' },
          { value: duration(total), label: 'agent time' },
          { value: `${wall.parallel.toFixed(1)}×`, label: 'agents at one time, mean' },
          { value: duration(wall.blockedMs), label: 'all agents waited for you' },
          { value: duration(wall.idleMs), label: 'no agent at work' },
        ]}
      />
    )
  return (
    <Tiles
      items={[
        { value: duration(total), label: 'agent time' },
        ...SPLIT.slice(0, 4).map((k) => ({
          value: duration(page.total[k.id]),
          label: `${k.name} · ${Math.round((page.total[k.id] / (total || 1)) * 100)}%`,
        })),
      ]}
    />
  )
}

function Against({ page }: { page: AgentTimePage }) {
  const rows = [{ name: 'Agent time', split: page.total, ms: whole(page.total) }]
  if (page.wall) rows.push({ name: 'Wall time', split: page.wall.time, ms: page.wall.wallMs })
  const marks = useMarks(rows.map((r) => r.ms))
  return (
    <Card
      title={page.wall ? 'Agent time against wall time' : 'Agent time'}
      legend={<Legend series={SPLIT} />}
    >
      <table class="ep-plain ep-against">
        <tbody>
          {rows.map((r, i) => (
            <tr key={r.name}>
              <th scope="row">{r.name}</th>
              <td>
                <Split
                  name={r.name}
                  max={whole(page.total)}
                  mark={(label) => marks.mark(i, label)}
                  parts={parts(r.split)}
                />
              </td>
              <td class="num">
                <b>{duration(r.ms)}</b>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {marks.tip}
    </Card>
  )
}

const HEIGHT = 96
const LEFT = 26
const AGENTS: Series[] = [
  { name: 'Agents', color: 'var(--s1)', pattern: 0 },
  { name: 'All wait for you', color: 'var(--s4)', pattern: 2 },
]

// Each cell of the drawing has the most agents in it, and whether all of them wait for you in most of it.
function cells(rows: AgentAtWork[], scale: Scale, count: number) {
  const out = Array.from({ length: count }, () => ({ agents: 0, blocked: 0 }))
  for (const row of rows) {
    const from = scale.x(Date.parse(row.start)) * count
    const to = scale.x(Date.parse(row.end)) * count
    for (let i = Math.floor(from); i < Math.min(count, to); i++) {
      const cell = out[i]
      if (!cell) continue
      cell.agents = Math.max(cell.agents, row.agents)
      if (row.blocked) cell.blocked += Math.min(to, i + 1) - Math.max(from, i)
    }
  }
  return out.map((c) => ({ agents: c.agents, blocked: c.blocked > 0.5 }))
}

function stretch(r: AgentAtWork): string {
  const [from, to] = [clock(r.start), clock(r.end)]
  const who = `${r.agents} ${r.agents === 1 ? 'agent' : 'agents'}${r.blocked ? ', all wait for you' : ''}`
  return `${day(r.start)}, ${from === to ? from : `${from} to ${to}`}: ${who}`
}

function Work({ rows }: { rows: AgentAtWork[] }) {
  const box = useRef<HTMLDivElement>(null)
  const width = useWidth(box)
  const marks = useMarks(rows.map((r) => r.agents))
  const from = Date.parse(rows[0]?.start ?? '')
  const to = Date.parse(rows.at(-1)?.end ?? '')
  const scale: Scale = { from, to, gaps: [], x: (at) => (at - from) / Math.max(1, to - from) }
  const plot = Math.max(0, width - LEFT - 4)
  const top = 2 * Math.max(1, Math.ceil(Math.max(0, ...rows.map((r) => r.agents)) / 2))
  const x = (at: string) => LEFT + scale.x(Date.parse(at)) * plot
  const y = (n: number) => HEIGHT - (n / top) * (HEIGHT - 10)
  const count = Math.max(1, Math.floor(plot / 2))
  const drawn = cells(rows, scale, count)
  const cell = plot / count
  const line = drawn
    .map((c, i) => `L${(LEFT + i * cell).toFixed(1)} ${y(c.agents).toFixed(1)}h${cell.toFixed(1)}`)
    .join('')
  return (
    <Card title="Agents at work" legend={<Legend series={AGENTS} />}>
      <div ref={box} class="ep-work">
        {width > 0 && (
          // biome-ignore lint/a11y/useSemanticElements: an SVG has no fieldset
          <svg
            width={width}
            height={HEIGHT + 22}
            role="group"
            aria-label={`Agents at work, from 0 to ${top}`}
          >
            <defs>
              <pattern id="ep-blocked" width="5" height="5" patternUnits="userSpaceOnUse">
                <rect class="blocked" width="5" height="5" />
                <circle class="dot" cx="2.5" cy="2.5" r="1.1" />
              </pattern>
            </defs>
            {[top, top / 2, 0].map((n) => (
              // biome-ignore lint/a11y/noAriaHiddenOnFocusable: an SVG group takes no focus
              <g key={n} aria-hidden="true">
                <path class="grid" d={`M${LEFT} ${y(n)}h${plot}`} />
                <text x={LEFT - 6} y={y(n) + 4} text-anchor="end">
                  {n}
                </text>
              </g>
            ))}
            {drawn.map(
              (c, i) =>
                c.blocked && (
                  <rect
                    key={i}
                    fill="url(#ep-blocked)"
                    x={LEFT + i * cell}
                    y={0}
                    width={cell}
                    height={HEIGHT}
                  />
                ),
            )}
            <path class="area" d={`M${LEFT} ${HEIGHT}${line}V${HEIGHT}Z`} />
            <path class="line" d={`M${LEFT} ${HEIGHT}${line}`} />
            {ticks(scale, plot).map((t) => (
              // biome-ignore lint/a11y/noAriaHiddenOnFocusable: an SVG group takes no focus
              <g key={t.x} aria-hidden="true">
                <path class="grid" d={`M${LEFT + t.x * plot} 0v${HEIGHT}`} />
                <text
                  class={t.day ? 'day' : undefined}
                  x={LEFT + t.x * plot}
                  y={HEIGHT + 16}
                  text-anchor={t.x * plot < 20 ? 'start' : plot - t.x * plot < 20 ? 'end' : 'middle'}
                >
                  {t.label}
                </text>
              </g>
            ))}
            {rows.map((r, i) => {
              const at = { x: x(r.start), width: Math.max(1, x(r.end) - x(r.start)) }
              return (
                <g key={r.start} {...marks.mark(i, stretch(r))}>
                  <rect class="hit" {...at} y={0} height={HEIGHT} />
                  <rect data-anchor="" class="at" {...at} y={y(r.agents)} height={HEIGHT - y(r.agents)} />
                </g>
              )
            })}
          </svg>
        )}
      </div>
      {marks.tip}
    </Card>
  )
}

const WAITS = [
  ['questions', 'Questions'],
  ['approvals', 'Approvals'],
  ['reviews', 'Reviews'],
] as const

function Waits({ page }: { page: AgentTimePage }) {
  return (
    <Card title="Waits for you">
      <table class="ep-plain ep-lines ep-waits">
        <thead>
          <tr>
            <th scope="col">Kind</th>
            {['Count', 'Total', 'Middle', 'Longest'].map((h) => (
              <th key={h} scope="col" class="num">
                {h}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {WAITS.map(([id, name]) => {
            const w = page.waits[id]
            return (
              w && (
                <tr key={id}>
                  <th scope="row">{name}</th>
                  <td class="num">{w.count}</td>
                  <td class="num">
                    <b>{duration(w.totalMs)}</b>
                  </td>
                  <td class="num">{duration(w.medianMs)}</td>
                  <td class="num">{duration(w.longestMs)}</td>
                </tr>
              )
            )
          })}
        </tbody>
      </table>
    </Card>
  )
}

const STEP_WORDS: Record<string, string> = {
  background: 'Background command',
  verify: 'Tests',
  other: 'Other command',
  ci: 'CI',
  question: 'Question to you',
  AskUserQuestion: 'Question to you',
}
const capital = (word: string) => word.charAt(0).toUpperCase() + word.slice(1)
// A name with a path says little: the words of the sub-kind show.
const stepName = (s: AgentSpan) =>
  s.name && !s.name.includes('/')
    ? (STEP_WORDS[s.name] ?? s.name)
    : (STEP_WORDS[s.sub ?? ''] ?? capital(s.sub || s.kind))

function Longest({ spans }: { spans: AgentSpan[] }) {
  return (
    <Card title="Longest steps">
      <table class="ep-plain ep-lines ep-longest">
        <thead class="sr">
          <tr>
            {['Duration', 'Waits on', 'Step', 'Start'].map((h) => (
              <th key={h} scope="col">
                {h}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {spans.slice(0, 5).map((s) => {
            const state = s.kind === 'you' ? 'you' : 'run'
            return (
              <tr key={s.id}>
                <td class="num">{duration(Date.parse(s.end) - Date.parse(s.start))}</td>
                <td>
                  <span class={`st ${state}`}>
                    <StatusGlyph state={state} />
                    <span>{SPLIT.find((k) => k.id === s.kind)?.name ?? capital(s.kind)}</span>
                  </span>
                </td>
                <td class="cut" title={stepName(s)}>
                  {stepName(s)}
                </td>
                <td class="num">
                  {day(s.start)}, {clock(s.start)}
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </Card>
  )
}

const TIES: Record<string, string> = {
  ledger: 'Work order',
  prompt: 'Task text',
  task: 'Task',
  parent: 'Parent',
  worktree: 'Worktree',
}

function ByItem({ items, view, wall }: { items: AgentTimeItem[]; view: EpicView; wall: boolean }) {
  const chosen = (i: AgentTimeItem) => (wall ? (i.wallMs ?? 0) : whole(i.time))
  const sorted = [...items].sort((a, b) => chosen(b) - chosen(a) || a.item.localeCompare(b.item))
  const drawn = sorted.filter((i) => whole(i.time) > 0)
  const max = Math.max(0, ...drawn.map((i) => whole(i.time)))
  const marks = useMarks(drawn.map((i) => whole(i.time)))
  const titles = new Map(view.members.map((m) => [m.key, m.title]))
  return (
    <Card title="By item" legend={<Legend series={SPLIT} />}>
      <div class="ep-wide">
        <table class="ep-plain ep-lines ep-time-items">
          <thead>
            <tr>
              <th scope="col">Item</th>
              <th scope="col">Title</th>
              <th scope="col">Split</th>
              <th scope="col" class="num">
                Agent time
              </th>
              <th scope="col" class="num">
                Wall share
              </th>
              <th scope="col" class="num">
                Ran alone
              </th>
              <th scope="col">Found by</th>
            </tr>
          </thead>
          <tbody>
            {sorted.map((i) => {
              const name = i.item === view.eventKey ? 'The epic itself' : i.item || 'No item'
              return (
                <tr key={i.item}>
                  <th scope="row">
                    {name === i.item ? (
                      <Link class="k" to={`item/${i.item}`}>
                        {name}
                      </Link>
                    ) : (
                      name
                    )}
                  </th>
                  <td class="cut" title={titles.get(i.item)}>
                    {titles.get(i.item)}
                  </td>
                  <td>
                    <Split
                      bare
                      name={name}
                      max={max}
                      mark={(label) => marks.mark(drawn.indexOf(i), label)}
                      parts={parts(i.time)}
                    />
                  </td>
                  <td class="num">
                    <b>{duration(whole(i.time))}</b>
                  </td>
                  <td class="num">{duration(i.wallMs ?? 0)}</td>
                  <td class="num">{i.aloneMs ? duration(i.aloneMs) : ''}</td>
                  <td>{i.tie && (TIES[i.tie] ?? capital(i.tie))}</td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
      {marks.tip}
    </Card>
  )
}

export const Time = withEpic(function TimeBody({ view, query }) {
  const time = useTime(view)
  const all = time.data.value?.wall
  const wall = query.get('time') === 'wall' ? all : undefined
  return (
    <>
      {all && (
        <div class="tools">
          <Segmented
            label="Count"
            value={wall ? 'wall' : 'agent'}
            options={[
              { value: 'agent', label: 'Agent time' },
              { value: 'wall', label: 'Wall time' },
            ]}
            onChange={(v) => setQuery({ time: v === 'wall' ? v : undefined })}
          />
          <span class="s m">
            {wall
              ? 'Each second counts one time. Agents that run at the same time share it.'
              : 'The time of all agents, added.'}
          </span>
        </div>
      )}
      <Pane class="ep-pane">
        <Loaded of={time} empty={(t) => (t.items.length ? undefined : 'No agent time for this epic.')}>
          {(page) => (
            <div class="ep-stack">
              <Figures page={page} wall={wall} />
              <Against page={page} />
              {page.wall && page.wall.atWork.length > 0 && <Work rows={page.wall.atWork} />}
              <div class="ep-two even">
                <Waits page={page} />
                <Longest spans={page.longest} />
              </div>
              <ByItem items={page.items} view={view} wall={!!wall} />
            </div>
          )}
        </Loaded>
      </Pane>
    </>
  )
})

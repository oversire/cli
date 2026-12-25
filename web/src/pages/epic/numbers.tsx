// The tabs "Usage", "Time" and "Timeline" of an epic.
import { useState } from 'preact/hooks'
import type { AgentTimeSplit } from '../../api/wire/agent-span'
import type { Event } from '../../api/wire/event'
import type { TokenCounts } from '../../api/wire/token-usage'
import { Button } from '../../ui/Button'
import { Facts } from '../../ui/Facts'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Section } from '../../ui/Section'
import { withEpic } from './body'
import { useEvents, useTime, useUsage } from './data'
import { count, day, duration, money } from './model'

const tokens = (t: TokenCounts) =>
  t.input + t.output + t.cacheRead + t.cacheWrite5m + t.cacheWrite1h + t.reasoning

const busy = (t: AgentTimeSplit) => t.model + t.tool + t.machine + t.remote

// Rows of numbers. The first column names the row.
function Table({ label, head, rows }: { label: string; head: string[]; rows: [string, ...string[]][] }) {
  return (
    <table class="epic-table">
      <caption class="sr">{label}</caption>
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
        {rows.map(([name, ...cells]) => (
          <tr key={name}>
            <th scope="row">{name.includes('-') ? <Link to={`item/${name}`}>{name}</Link> : name}</th>
            {cells.map((c, i) => (
              <td key={head[i + 1]}>{c}</td>
            ))}
          </tr>
        ))}
      </tbody>
    </table>
  )
}

export const Usage = withEpic(function UsageBody({ view }) {
  const usage = useUsage(view)
  return (
    <Loaded of={usage} empty={(u) => (u.groups.length ? undefined : 'No usage data for this epic.')}>
      {(u) => (
        <>
          <p>
            {count(tokens(u.total.tokens))} tokens
            {u.total.cost && `, ${money(u.total.cost.usd)}`}
            {u.total.cost?.provisional && ' (provisional)'}
          </p>
          <Table
            label="Usage of each item"
            head={['Item', 'Tokens', 'Cost']}
            rows={u.groups.map((g) => [
              g.key.item || 'No item',
              count(tokens(g.tokens)),
              g.cost ? money(g.cost.usd) : 'No price',
            ])}
          />
          {u.more && <p class="s m">The daemon did not send all rows.</p>}
        </>
      )}
    </Loaded>
  )
})

export const Time = withEpic(function TimeBody({ view }) {
  const time = useTime(view)
  return (
    <Loaded of={time} empty={(t) => (t.items.length ? undefined : 'No agent time for this epic.')}>
      {(t) => (
        <>
          <Facts
            items={[
              { term: 'Active', value: duration(t.activeMs) },
              { term: 'Model', value: duration(t.total.model) },
              { term: 'Tools', value: duration(t.total.tool) },
              { term: 'Waits for you', value: duration(t.total.you) },
              { term: 'Idle', value: duration(t.idleMs) },
            ]}
          />
          <Section title="Items">
            <Table
              label="Agent time of each item"
              head={['Item', 'Active', 'Waits for you']}
              rows={t.items.map((i) => [i.item || 'No item', duration(i.activeMs), duration(i.time.you)])}
            />
          </Section>
          <Section title="Phases">
            <Table
              label="Agent time of each phase"
              head={['Phase', 'Work', 'Waits for you']}
              rows={t.phases.map((p) => [p.phase || 'Other', duration(busy(p.time)), duration(p.time.you)])}
            />
          </Section>
        </>
      )}
    </Loaded>
  )
})

const STEP = 100

function TimelineRow({ row }: { row: Event }) {
  const at = new Date(row.at)
  return (
    <li>
      <time class="s m" dateTime={row.at}>
        {day(row.at)} {at.toTimeString().slice(0, 5)}
      </time>
      <span class="grow">
        {row.summary || row.kind}
        <span class="s m"> · {row.actor}</span>
      </span>
      {row.item?.includes('-') && !row.item.includes(':') && (
        <Link class="k" to={`item/${row.item}`}>
          {row.item}
        </Link>
      )}
    </li>
  )
}

export const Timeline = withEpic(function TimelineBody({ view }) {
  const events = useEvents(view)
  const [shown, setShown] = useState(STEP)
  return (
    <Loaded of={events} empty={(rows) => (rows.length ? undefined : 'No events.')}>
      {(rows) => (
        <>
          <ol class="epic-timeline" aria-label="Timeline, newest first">
            {rows
              .slice(-shown)
              .reverse()
              .map((row) => (
                <TimelineRow key={row.seq} row={row} />
              ))}
          </ol>
          {rows.length > shown && <Button onClick={() => setShown(shown + STEP)}>Show older events</Button>}
        </>
      )}
    </Loaded>
  )
})

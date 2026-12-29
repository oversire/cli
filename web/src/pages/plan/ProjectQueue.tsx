// The queue of one project: what runs, what comes next, what waits and what needs you.
import { useMemo, useRef, useState } from 'preact/hooks'
import { get } from '../../api/client'
import { useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { EventPage } from '../../api/wire/event'
import type { QueuePlanChange, QueueProject } from '../../api/wire/plan'
import { type Command, type RouteProps, useKeys } from '../../shell/registry'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { Checkbox } from '../../ui/Checkbox'
import { keyWidth } from '../../ui/columns'
import { IconButton } from '../../ui/IconButton'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Menu } from '../../ui/Menu'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import { TextInput } from '../../ui/TextInput'
import { type NextRow, nextRows, useQueues, waitRows } from '../work-kit/queue'
import { write } from './data'
import { dateLabel } from './mapModel'
import {
  acceptCall,
  autopilotWords,
  type Call,
  canMove,
  moveCall,
  slotText,
  startCalls,
  stopWords,
  timeText,
  todayQuery,
} from './queue'
import './plan.css'

// Sends the calls in order, and stops at the first one that does not run. Then the page reads the queue again.
export async function send(calls: Call[], changed: () => void, say = false): Promise<void> {
  for (const [id, args] of calls) if (!(await write(id, args, say))) break
  changed()
}

export function StartButton({ row, changed }: { row: { key: string; entry: boolean }; changed(): void }) {
  const start = async () => {
    const body = 'It starts now, also when no slot is free.'
    if (await ask({ title: `Start ${row.key} now?`, body, yes: 'Start now' })) {
      await send(startCalls(row), changed, true)
    }
  }
  return (
    <Button small aria-label={`Start ${row.key} now`} onClick={() => void start()}>
      Start now
    </Button>
  )
}

// A suggestion of the planner. An unchecked line is left out.
export function Change({ change, changed }: { change: QueuePlanChange; changed(): void }) {
  const [off, setOff] = useState<ReadonlySet<number>>(new Set())
  const write = canWrite.value
  return (
    <div class="plan-change">
      <p class="s m">
        {timeText(change.createdAt, new Date())}
        {change.overlaps && `. It will ${change.overlaps}.`}
      </p>
      <ul>
        {change.lines.map((l) => (
          <li key={l.index}>
            {write ? (
              <Checkbox
                label={l.text}
                checked={!off.has(l.index)}
                onChange={(on) => {
                  const next = new Set(off)
                  if (on) next.delete(l.index)
                  else next.add(l.index)
                  setOff(next)
                }}
              />
            ) : (
              <span>{l.text}</span>
            )}
            <div class="s m">{l.reason}</div>
          </li>
        ))}
      </ul>
      {write && (
        <div class="f plan-wrap">
          <Button
            small
            kind="main"
            disabled={off.size === change.lines.length}
            onClick={() => void send([acceptCall(change.id, change.lines, off)], changed, true)}
          >
            Accept the checked lines
          </Button>
          <Button
            small
            kind="ghost"
            onClick={() => void send([['plan.dismiss', { id: change.id }]], changed)}
          >
            Dismiss
          </Button>
        </div>
      )}
    </div>
  )
}

// The reason of a row. The column cuts a long one.
export function Why({ text }: { text: string | undefined }) {
  return (
    <span class="fact" title={text}>
      {text}
    </span>
  )
}

export function PauseMenu({ label, call, changed }: { label: string; call: Call; changed(): void }) {
  const [id, args] = call
  const pause = (length: string) => () => void send([[id, { ...args, for: length }]], changed)
  return (
    <Menu
      trigger={
        <button type="button" class="btn">
          {label}
        </button>
      }
      items={[
        { label: 'For 1 hour', run: pause('1h') },
        { label: 'For 4 hours', run: pause('4h') },
        { label: 'Until tomorrow', run: pause('until tomorrow') },
      ]}
    />
  )
}

function Ask({ p, changed }: { p: QueueProject; changed(): void }) {
  const asked = p.autopilot.ask
  if (asked?.state !== 'waits') return null
  const answer = (value: string) => () =>
    void send([['autopilot.answer', { project: p.key, answer: value }]], changed, true)
  return (
    <div class="note" role="status">
      <Status state="you">
        {asked.agent} asks to turn on autopilot of {p.key}.
      </Status>
      <span class="grow" />
      {canWrite.value && (
        <>
          <Button small kind="main" onClick={answer('yes')}>
            Yes
          </Button>
          <Button small onClick={answer('no')}>
            No
          </Button>
          <Button small kind="ghost" onClick={answer('always')}>
            Always
          </Button>
        </>
      )}
    </div>
  )
}

function Head({ p, changed }: { p: QueueProject; changed(): void }) {
  const words = autopilotWords(p.autopilot, new Date())
  const ends = p.autopilot.forecastEnd
  return (
    <div class="f plan-wrap">
      <div class="grow plan-state">
        <Status state={words.state}>{words.title}</Status>
        <div class="s m">
          {[`${slotText(p)}.`, ends && `Ends about ${dateLabel(ends)}.`, words.body]
            .filter(Boolean)
            .join(' ')}
        </div>
      </div>
      {canWrite.value && p.autopilot.state === 'on' && (
        <PauseMenu label="Pause" call={['autopilot.pause', { project: p.key }]} changed={changed} />
      )}
      {canWrite.value && p.autopilot.state === 'paused' && (
        <Button onClick={() => void send([['autopilot.resume', { project: p.key }]], changed, true)}>
          Resume
        </Button>
      )}
    </div>
  )
}

function Now({ p, changed }: { p: QueueProject; changed(): void }) {
  const running = p.lane.running
  const steps = new Map(p.autopilot.running?.map((r) => [r.key, r]))
  return (
    <Section title="Now" count={running.length}>
      {running.length > 0 && (
        <Rows label="Items that run" cols="next">
          {running.map((r) => {
            const step = steps.get(r.key)
            const place = step?.stepName && `${step.stepName}, step ${step.position} of ${step.steps}`
            return (
              <Row
                key={r.key}
                id={`now:${r.key}`}
                to={`item/${r.key}`}
                title={r.title || r.key}
                k={r.key}
                state="run"
                cells={[<Why text={place || undefined} />]}
                actions={
                  canWrite.value &&
                  step && (
                    <Button
                      small
                      aria-label={`Skip ${r.key}`}
                      title="Autopilot no longer follows the item. The step goes on."
                      onClick={() => void send([['autopilot.skip', { key: r.key }]], changed, true)}
                    >
                      Skip
                    </Button>
                  )
                }
              />
            )
          })}
        </Rows>
      )}
      {running.length < p.slots && <p class="m">A slot is free.</p>}
    </Section>
  )
}

function Moves({ rows, at, changed }: { rows: NextRow[]; at: number; changed(): void }) {
  const row = rows[at] as NextRow
  const { key } = row
  const move = (by: -1 | 1) => () => void send([['queue.move', { key, by }]], changed)
  return (
    <>
      {row.pinned && (
        <>
          <IconButton
            small
            icon="up"
            label={`Move up ${key}`}
            disabled={!canMove(rows, at, -1)}
            onClick={move(-1)}
          />
          <IconButton
            small
            icon="down"
            label={`Move down ${key}`}
            disabled={!canMove(rows, at, 1)}
            onClick={move(1)}
          />
        </>
      )}
      <Button
        small
        aria-label={`${row.pinned ? 'Unpin' : 'Pin'} ${key}`}
        onClick={() => void send([['queue.pin', { key, off: row.pinned }]], changed)}
      >
        {row.pinned ? 'Unpin' : 'Pin'}
      </Button>
      {row.entry && (
        <IconButton
          small
          icon="x"
          label={`Remove ${key} from the queue`}
          onClick={() => void send([['queue.remove', { key }]], changed)}
        />
      )}
      <StartButton row={row} changed={changed} />
    </>
  )
}

// Alt+Up and Alt+Down move the next item that has the focus.
function useMoveKeys(rows: NextRow[], changed: () => void): void {
  const now = useRef({ rows, changed })
  now.current = { rows, changed }
  const commands = useMemo<Command[]>(() => {
    const move = (by: -1 | 1) => () => {
      const link = document.activeElement?.closest('.plan-next .row')?.querySelector<HTMLElement>('.lk')
      const call = link && moveCall(now.current.rows, link.dataset.fid?.slice(5) ?? '', by)
      if (call && canWrite.value) void send([call], now.current.changed)
    }
    return [
      { id: 'queue.moveUp', title: 'Move the next item up', keys: 'Alt+ArrowUp', run: move(-1) },
      { id: 'queue.moveDown', title: 'Move the next item down', keys: 'Alt+ArrowDown', run: move(1) },
    ]
  }, [])
  useKeys(commands)
}

function Next({ p, changed }: { p: QueueProject; changed(): void }) {
  const rows = nextRows(p)
  useMoveKeys(rows, changed)
  return (
    <Section title="Next" count={rows.length}>
      {p.planError && <p class="m">{p.planError}</p>}
      {p.lane.error && <p role="alert">{p.lane.error}</p>}
      {rows.length === 0 && <p class="m">No item is ready.</p>}
      {rows.length > 0 && (
        <div class="plan-next">
          <Rows label="Next items" cols="next">
            {rows.map((r, at) => (
              <Row
                key={r.key}
                id={`next:${r.key}`}
                to={`item/${r.key}`}
                title={r.title || r.key}
                k={r.key}
                lead={<span class="s m">{at + 1}</span>}
                showActions
                cells={[<Why text={r.why} />]}
                actions={canWrite.value && <Moves rows={rows} at={at} changed={changed} />}
              />
            ))}
          </Rows>
        </div>
      )}
    </Section>
  )
}

function Add({ changed }: { changed(): void }) {
  const [key, setKey] = useState('')
  return (
    <form
      class="f plan-wrap"
      onSubmit={async (e) => {
        e.preventDefault()
        const item = key.trim().toUpperCase()
        if (!item || !(await write('queue.add', { key: item }, true))) return
        setKey('')
        changed()
      }}
    >
      <TextInput
        aria-label="Key of the item to add"
        placeholder="Key of an item"
        value={key}
        onInput={(e) => setKey(e.currentTarget.value)}
      />
      <Button type="submit" disabled={!key.trim()}>
        Add an item
      </Button>
    </form>
  )
}

function Waiting({ p, changed }: { p: QueueProject; changed(): void }) {
  const rows = waitRows(p)
  if (!rows.length) return null
  return (
    <Section title="Waiting" count={rows.length}>
      <Rows label="Items that wait" cols="next">
        {rows.map((r) => (
          <Row
            key={r.key}
            id={`wait:${r.key}`}
            to={`item/${r.key}`}
            title={r.title || r.key}
            k={r.key}
            state="wait"
            cells={[<Why text={r.text} />]}
            actions={
              canWrite.value &&
              r.entry && (
                <IconButton
                  small
                  icon="x"
                  label={`Remove ${r.key} from the queue`}
                  onClick={() => void send([['queue.remove', { key: r.key }]], changed)}
                />
              )
            }
          />
        ))}
      </Rows>
    </Section>
  )
}

function Lists({ p }: { p: QueueProject }) {
  return (
    <>
      {p.needs.length > 0 && (
        <Section title="Needs you" count={p.needs.length}>
          <Rows label="Items that need you" cols="next">
            {p.needs.map((n) => (
              <Row
                key={n.key}
                id={`need:${n.key}`}
                to={`item/${n.key}`}
                title={n.title || n.key}
                k={n.key}
                state={stopWords(n.reason).state}
                cells={[<Why text={[stopWords(n.reason).word, n.note].filter(Boolean).join('. ')} />]}
              />
            ))}
          </Rows>
        </Section>
      )}
      {p.merged.length > 0 && (
        <Section title="Merged today" count={p.merged.length}>
          <Rows label="Items merged today" cols="next">
            {p.merged.map((m) => (
              <Row
                key={m.key}
                id={`merged:${m.key}`}
                to={`item/${m.key}`}
                title={m.title || m.key}
                k={m.key}
                state="pass"
                cells={[<Why text={m.at ? timeText(m.at, new Date()) : undefined} />]}
              />
            ))}
          </Rows>
        </Section>
      )}
    </>
  )
}

function Today({ project }: { project: string }) {
  const events = useResource(
    `plan.events:${project}`,
    (signal) => get<EventPage>('/v1/events/rows', { query: todayQuery(project, new Date()), signal }),
    [`project/${project}`],
  )
  const rows = events.data.value?.events ?? []
  if (!rows.length) return null
  return (
    <Section title="Today in the queue" count={rows.length}>
      <ul class="plan-events s">
        {rows.map((e) => (
          <li key={e.id}>
            <span class="m n">{timeText(String(e.at), new Date())}</span>
            {e.item && <Link to={`item/${e.item}`}>{e.item}</Link>}
            <span>{e.summary}</span>
          </li>
        ))}
      </ul>
    </Section>
  )
}

export function ProjectQueue({ params }: RouteProps) {
  const project = (params.key ?? '').toUpperCase()
  const queues = useQueues(project)
  const changed = () => void queues.reload()
  return (
    <Loaded of={queues}>
      {(view) => {
        const p = view.projects[0]
        if (!p) return <p class="empty">OverSire does not track {project}.</p>
        const keys = [p.lane.running, p.needs, p.merged, nextRows(p), waitRows(p)].flat().map((r) => r.key)
        return (
          <div class="plan-queue" style={{ '--k': keyWidth(keys) }}>
            <Ask p={p} changed={changed} />
            <Head p={p} changed={changed} />
            <Now p={p} changed={changed} />
            <Lists p={p} />
            <Next p={p} changed={changed} />
            {canWrite.value && <Add changed={changed} />}
            <Waiting p={p} changed={changed} />
            {p.suggestions.length > 0 && (
              <Section title="Plan changes" count={p.suggestions.length}>
                {p.suggestions.map((c) => (
                  <Change key={c.id} change={c} changed={changed} />
                ))}
              </Section>
            )}
            <Today project={p.key} />
            <p class="f plan-wrap s">
              <Link to={`project/${p.key}/settings`}>Queue settings</Link>
              <Link to={`project/${p.key}/settings`}>Runbooks and where sessions open</Link>
            </p>
          </div>
        )
      }}
    </Loaded>
  )
}

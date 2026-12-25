// The sections of Home that tell what runs now: the digest, the agents, what moves, the tests and the reviews.
import type { ComponentChildren } from 'preact'
import { useState } from 'preact/hooks'
import { get } from '../../api/client'
import { type Resource, useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { CIRunsPage } from '../../api/wire/ci'
import type { DaemonSessionsPage } from '../../api/wire/daemon'
import type { EventPage } from '../../api/wire/event'
import type { ReviewSummary, ReviewsPage } from '../../api/wire/review'
import type { VerifyRunsPage } from '../../api/wire/verify-run'
import type { CIDigest } from '../../api/wire/work'
import { Box } from '../../ui/Box'
import { Button } from '../../ui/Button'
import { Lane } from '../../ui/Lane'
import { Link } from '../../ui/Link'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import type { StatusKind } from '../../ui/StatusGlyph'
import { age } from '../work-kit/item'
import { digest, queue } from '../work-kit/reads'
import { type Track, tracks } from './model'

const HOURS = 6 * 3_600_000

const clock = new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit' })
const time = (at: number | string) => clock.format(new Date(at))

type PartProps<T, R> = {
  title: string
  of: Resource<T>
  rows(data: T): R[]
  end?: ComponentChildren
  children(rows: R[]): ComponentChildren
}

// A section that shows only when it has rows, or when its read fails.
function Part<T, R>({ title, of, rows, end, children }: PartProps<T, R>) {
  const data = of.data.value
  if (data === undefined ? !of.error.value : !of.error.value && rows(data).length === 0) return null
  return (
    <Section title={title} end={end}>
      <Loaded of={of}>{(d) => <>{children(rows(d))}</>}</Loaded>
    </Section>
  )
}

const DISMISSED = 'oversire.home.digest'

export function Digest() {
  const of = useResource<CIDigest>('home.digest', digest, { poke: true, store: true })
  const [dismissed, setDismissed] = useState(() => localStorage.getItem(DISMISSED))
  const d = of.data.value
  if (!d?.facts.length || d.day === dismissed) return null
  const dismiss = () => {
    localStorage.setItem(DISMISSED, d.day)
    setDismissed(d.day)
  }
  return (
    <Section
      title="Morning digest"
      end={
        <Button small kind="ghost" onClick={dismiss}>
          Dismiss
        </Button>
      }
    >
      <Box>
        {d.summary && <p>{d.summary}</p>}
        <ul class="home-facts">
          {d.facts.map((f) => (
            <li key={f}>{f}</li>
          ))}
        </ul>
      </Box>
    </Section>
  )
}

const WORDS: Record<Track['state'], [StatusKind, string]> = {
  needs: ['you', 'Needs you'],
  runs: ['run', 'Runs'],
  idle: ['idle', 'Idle'],
  done: ['stop', 'Done'],
}

async function lanes(signal: AbortSignal) {
  const to = Date.now()
  const from = to - HOURS
  const query = {
    newest: 1,
    limit: 1000,
    kinds: 'session.*,turn.*,wait.*',
    since: new Date(from).toISOString(),
  }
  const page = await get<EventPage>('/v1/events/rows', { query, signal })
  return { from, to, tracks: tracks(page.events, from, to) }
}

export function Agents() {
  const of = useResource('home.lanes', lanes, {
    event: (frame) =>
      /^(session|turn|wait)\./.test((frame.event as { kind?: string } | undefined)?.kind ?? ''),
  })
  const data = of.data.value
  return (
    <Part title="Agents in time" of={of} rows={(d) => d.tracks}>
      {(list) => (
        <>
          <ul class="rows home-lanes" aria-label="Agents in time">
            {list.map((t) => {
              const [state, word] = WORDS[t.state]
              const name = t.item ?? t.actor
              return (
                <li class="home-lane" key={t.session}>
                  <span class="cut">
                    {t.item ? (
                      <Link to={`item/${t.item}/session`} data-fid={`lane:${t.session}`}>
                        {t.item}
                      </Link>
                    ) : (
                      t.actor
                    )}
                    {t.item && <span class="s m"> {t.actor}</span>}
                  </span>
                  <Lane
                    label={`${name}: ${word}`}
                    spans={t.spans}
                    from={data?.from ?? 0}
                    to={data?.to ?? 0}
                    ended={t.state === 'done'}
                  />
                  <Status state={state}>{word}</Status>
                </li>
              )
            })}
          </ul>
          {data && (
            <div class="home-lane s m" aria-hidden="true">
              <span />
              <span class="f">
                <span class="grow">{time(data.from)}</span>
                <span>{time(data.to)}</span>
              </span>
              <span />
            </div>
          )}
        </>
      )}
    </Part>
  )
}

type Move = { id: string; state: StatusKind; word: string; body: ComponentChildren }

// The sessions that wait for a limit, the CI runs that run, and the next item of the queue.
export function Moving() {
  const sessions = useResource(
    'home.sessions',
    (signal) => get<DaemonSessionsPage>('/v1/sessions', { query: { schema: 3 }, signal }),
    { poke: true, event: true },
  )
  const ci = useResource(
    'home.ci',
    (signal) => get<CIRunsPage>('/v1/ci/runs', { query: { limit: 100 }, signal }),
    { poke: true, store: true },
  )
  const q = useResource('home.queue', queue, { poke: true, store: true })
  const limited: Move[] = (sessions.data.value?.sessions ?? []).flatMap((s) =>
    s.limit?.resume === 'planned' && s.limit.resumeAt
      ? [
          {
            id: s.id,
            state: 'wait' as const,
            word: 'Limit',
            body: `${s.key ?? s.harness} resumes ${time(s.limit.resumeAt)}`,
          },
        ]
      : [],
  )
  const running: Move[] = (ci.data.value?.runs ?? [])
    .filter((r) => r.status !== 'completed' && !r.ignored)
    .map((r) => ({
      id: r.id,
      state: 'run',
      word: 'CI',
      body: (
        <a href={r.url} target="_blank" rel="noopener">
          {[r.repo, r.workflow ?? r.name, r.branch].filter(Boolean).join(' · ')}
        </a>
      ),
    }))
  // An entry that waits for something else is not next.
  const entries = (q.data.value?.lanes ?? []).flatMap((l) => l.entries as { key: string; waits?: unknown }[])
  const next = entries.find((e) => !e.waits)
  const queued: Move[] = next
    ? [
        {
          id: 'next',
          state: 'queue',
          word: 'Queue',
          body: (
            <>
              Next: <Link to={`item/${next.key}`}>{next.key}</Link> when a slot is free
            </>
          ),
        },
      ]
    : []
  const moves = [...limited, ...running, ...queued]
  const failed = sessions.error.value ?? ci.error.value ?? q.error.value
  if (!moves.length && !failed) return null
  return (
    <Section title="Moving now">
      {failed && (
        <p class="note">
          <Status state="warn">Not all data</Status>
          <span class="grow">{failed.message}</span>
        </p>
      )}
      <ul class="rows" aria-label="Moving now">
        {moves.map((m) => (
          <li class="home-move" key={m.id}>
            <Status state={m.state}>{m.word}</Status>
            <span>{m.body}</span>
          </li>
        ))}
      </ul>
    </Section>
  )
}

export function Tests() {
  const of = useResource(
    'home.verify',
    (signal) => get<VerifyRunsPage>('/v1/verify/runs', { query: { state: 'running', limit: 3 }, signal }),
    { verify: true },
  )
  const now = new Date()
  return (
    <Part
      title="Tests now"
      of={of}
      rows={(d) => d.runs}
      end={
        <LinkButton small kind="ghost" to="runs">
          Live runs
        </LinkButton>
      }
    >
      {(runs) => (
        <ul class="rows" aria-label="Tests now">
          {runs.map((r) => (
            <li class="home-move" key={r.id}>
              <Status state="run">Runs</Status>
              <span class="k">{r.command ?? r.tool}</span>
              <span class="s m">
                {[r.repo, r.item, r.machine, r.startedAt && age(r.startedAt, now)]
                  .filter(Boolean)
                  .join(' · ')}
              </span>
            </li>
          ))}
        </ul>
      )}
    </Part>
  )
}

// Home merges nothing. "Merge" opens the merge dialog of the review desk.
function Review({ r }: { r: ReviewSummary }) {
  const to = `item/${r.key}/changes?machine=${encodeURIComponent(r.machine)}`
  const added = r.repos.reduce((n, repo) => n + repo.added, 0)
  const removed = r.repos.reduce((n, repo) => n + repo.removed, 0)
  return (
    <Row
      id={`review:${r.machine}:${r.key}`}
      to={to}
      title={r.title ?? r.key}
      state="wait"
      k={r.key}
      sub={`${r.repos.map((repo) => repo.name).join(', ')} · +${added} −${removed}`}
      actions={
        <>
          <LinkButton small to={to}>
            Review
          </LinkButton>
          {canWrite.value && (
            <LinkButton small to={`${to}&merge=1`}>
              Merge
            </LinkButton>
          )}
        </>
      }
      showActions
    />
  )
}

export function Ready() {
  const of = useResource(
    'home.reviews',
    (signal) => get<ReviewsPage>('/v1/reviews', { query: { all: 1 }, signal }),
    { review: true, poke: true },
  )
  return (
    <Part
      title="Ready to land"
      of={of}
      rows={(d) => d.reviews.filter((r) => r.kind === 'code' && r.state === 'ready')}
    >
      {(list) => (
        <div class="home-list">
          <Rows label="Ready to land">
            {list.map((r) => (
              <Review key={`${r.machine}:${r.key}`} r={r} />
            ))}
          </Rows>
        </div>
      )}
    </Part>
  )
}

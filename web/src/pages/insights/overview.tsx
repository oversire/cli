import { useState } from 'preact/hooks'
import { ApiError, errorText, get } from '../../api/client'
import { resource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { AppCallResult } from '../../api/wire/app-call'
import type { CIRepoStats, CIStats } from '../../api/wire/ci-stats'
import type { VerifyNote } from '../../api/wire/verify-findings-ai'
import type { RouteProps } from '../../shell/registry'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { Facts } from '../../ui/Facts'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Section } from '../../ui/Section'
import { toast } from '../../ui/toast'
import { DayBars, Spark, Table } from './charts'
import { ciAnswer, day, delta, int, one, percent, periodText, plural } from './format'
import { act, ciStats, DaysSwitch, Frame, findingCounts, keep, OrgMenu, range, Tiles, useLive } from './frame'

// The data of insights.summary.
type Summary = {
  runs: { failing: number; running: number; passRate7d: number | null; passRateDaily: (number | null)[] }
  prs: { open: number; reviewsWaiting: number; oldestReview: string | null }
  items: { mineInProgress: number; mineNotStarted: number; closedPerDay: number[] }
  merged: { perDay: number[] | null }
  sessions: { open: number; working: number; hoursPerDay: number[] }
  weekStart: string
}

const summary = resource(
  'insights:summary',
  async (signal) => {
    const r = await get<AppCallResult>('/v1/actions/insights.summary', { query: { args: '{}' }, signal })
    if (r.status !== 'ok') throw new ApiError(0, r.summary)
    return r.data as Summary
  },
  { mirror: true, poke: true },
)

// Undefined is no note yet.
const note = resource(
  'insights:note',
  (signal) =>
    get<VerifyNote>('/v1/verify/note', { signal }).catch((e: unknown) => {
      if (e instanceof ApiError && e.status === 404) return null
      throw e
    }),
  { verifyFinding: true },
)

export function Overview({ query }: RouteProps) {
  const r = range(query)
  const stats = useLive(ciStats(r))
  const counts = useLive(findingCounts(r.org))
  const s = stats.data.value
  const found = counts.data.value?.counts?.new ?? 0
  return (
    <Frame
      title={s ? ciAnswer(s.current.minutes, s.previous.minutes, s.previousDays ?? 0, found) : 'Overview'}
      answer={s && periodText(s.days, s.previousDays ?? 0)}
      actions={
        <>
          <OrgMenu org={r.org} />
          <DaysSwitch days={r.days} />
        </>
      }
    >
      <Loaded of={stats}>
        {(s) => (s.current.runs || s.previous.runs ? <CI stats={s} /> : <NoHistory />)}
      </Loaded>
      <div class="two-c">
        <Work />
        <Note />
      </div>
      <Loaded of={stats}>{(s) => <Repos repos={s.repos} />}</Loaded>
    </Frame>
  )
}

export function NoHistory() {
  return (
    <p class="empty">
      No finished runs yet. <Link to="settings/projects/repos">Set the repositories</Link>
    </p>
  )
}

function CI({ stats }: { stats: CIStats }) {
  const { current: c, previous: p, days } = stats
  const known = (stats.previousDays ?? 0) > 0
  const d = (...args: Parameters<typeof delta>) => (known ? delta(...args) : undefined)
  return (
    <>
      <Tiles
        tiles={[
          { label: 'Runs', value: int(c.runs), delta: d(c.runs, p.runs), to: keep('insights/ci') },
          {
            label: 'Run-minutes, est.',
            value: int(c.minutes),
            delta: d(c.minutes, p.minutes, { upIsBad: true }),
            to: keep('insights/ci'),
          },
          {
            label: 'Pass rate',
            value: percent(c.passRate),
            delta: d(c.passRate, p.passRate, { change: 'points', upIsBad: false, format: percent }),
          },
          {
            label: 'Median minutes',
            value: one(c.medianMinutes),
            delta: d(c.medianMinutes, p.medianMinutes, { change: 'plain', upIsBad: true, format: one }),
          },
          {
            label: 'Reruns',
            value: int(c.reruns),
            delta: d(c.reruns, p.reruns, { change: 'plain', upIsBad: true }),
          },
          {
            label: 'Hung runs',
            value: int(c.hung),
            delta: d(c.hung, p.hung, { change: 'plain', upIsBad: true }),
            ...(c.hungMinutes ? { note: `${int(c.hungMinutes)} min`, to: keep('insights/findings') } : {}),
          },
        ]}
      />
      <DayBars
        title="Run-minutes each day, est."
        column="Run-minutes"
        days={stats.daily.map((x) => ({
          key: x.day,
          label: day(x.day),
          value: x.minutes,
          before: x.previousMinutes,
        }))}
        text={(v) => plural(Math.round(v), 'minute')}
        format={int}
        {...(known ? { beforeNote: `Outline: the ${days} days before.` } : {})}
      />
    </>
  )
}

// "This week" and "Now" of the work, from the home.
function Work() {
  useLive(summary)
  return (
    <div class="stack">
      <Loaded of={summary}>
        {(s) => {
          const merged = s.merged.perDay
          const total = (xs: number[]) => xs.reduce((a, b) => a + b, 0)
          const days = s.items.closedPerDay.map((closed, n) => ({
            date: new Date(Date.parse(s.weekStart) + n * 86_400_000).toISOString(),
            closed,
            merged: merged?.[n],
            hours: s.sessions.hoursPerDay[n] ?? 0,
          }))
          return (
            <>
              <Section title="This week">
                <Table
                  head={['Day', 'Items closed', 'PRs merged', 'Session hours, est.']}
                  rows={[
                    ...days.map((x) => [day(x.date), x.closed, x.merged ?? '—', one(x.hours)]),
                    [
                      <b key="t">Week</b>,
                      total(s.items.closedPerDay),
                      merged ? total(merged) : '—',
                      one(total(s.sessions.hoursPerDay)),
                    ],
                  ]}
                />
              </Section>
              <Section title="Now">
                <Facts
                  items={[
                    {
                      term: 'CI pass rate, 7 days',
                      value: (
                        <span class="f">
                          {s.runs.passRate7d === null ? '—' : percent(s.runs.passRate7d)}
                          <Spark
                            values={s.runs.passRateDaily}
                            label={`Pass rate of each day, oldest first: ${s.runs.passRateDaily
                              .map((v) => (v === null ? 'no runs' : percent(v)))
                              .join(', ')}`}
                          />
                        </span>
                      ),
                    },
                    {
                      term: 'Runs',
                      value: (
                        <>
                          <Link to="runs/failed">{int(s.runs.failing)} failing</Link> ·{' '}
                          <Link to="runs/running">{int(s.runs.running)} running</Link>
                        </>
                      ),
                    },
                    {
                      term: 'Pull requests',
                      value: (
                        <>
                          <Link to="prs">{int(s.prs.open)} open</Link> ·{' '}
                          {plural(s.prs.reviewsWaiting, 'review')} wait
                          {s.prs.oldestReview && `, the oldest since ${day(s.prs.oldestReview)}`}
                        </>
                      ),
                    },
                    {
                      term: 'Your items',
                      value: (
                        <Link to="work">
                          {int(s.items.mineInProgress)} in progress, {int(s.items.mineNotStarted)} not started
                        </Link>
                      ),
                    },
                    {
                      term: 'Sessions',
                      value: (
                        <Link to="sessions">
                          {int(s.sessions.open)} open, {int(s.sessions.working)} working
                        </Link>
                      ),
                    },
                  ]}
                />
              </Section>
            </>
          )
        }}
      </Loaded>
    </div>
  )
}

function Note() {
  useLive(note)
  const [ranking, setRanking] = useState(false)
  const rank = () => {
    setRanking(true)
    act('finding.rank', {})
      .then((r) => {
        announce(r.summary || 'The findings have a new rank.')
        return note.reload()
      })
      .catch((e: unknown) => toast({ title: 'Could not rank', body: errorText(e), state: 'fail' }))
      .finally(() => setRanking(false))
  }
  const n = note.data.value
  return (
    <Section
      title="What changed"
      {...(canWrite.value
        ? {
            end: (
              <Button small disabled={ranking} onClick={rank}>
                {ranking ? 'Ranking' : 'Rank again'}
              </Button>
            ),
          }
        : {})}
    >
      <Loaded of={note}>
        {() =>
          n ? (
            <div class="box">
              <p class="s m">AI summary, {day(n.at)}</p>
              {n.text.split('\n').map((line, i) => (
                <p key={i}>{line}</p>
              ))}
            </div>
          ) : (
            <p class="m">No summary yet. The weekly AI job writes it.</p>
          )
        }
      </Loaded>
    </Section>
  )
}

type OrgLine = CIRepoStats & { repos: CIRepoStats[] }

// The organizations with their sums, the largest first. The rates of a sum weigh each repository by its runs.
function byOrg(repos: CIRepoStats[]): OrgLine[] {
  const orgs = new Map<string, CIRepoStats[]>()
  for (const r of repos) orgs.set(r.org, [...(orgs.get(r.org) ?? []), r])
  return [...orgs]
    .map(([org, list]) => {
      const sum = (f: (r: CIRepoStats) => number) => list.reduce((a, r) => a + f(r), 0)
      const runs = sum((r) => r.runs)
      const mean = (f: (r: CIRepoStats) => number) => (runs ? sum((r) => f(r) * r.runs) / runs : 0)
      return {
        repo: org,
        org,
        runs,
        minutes: sum((r) => r.minutes),
        previousMinutes: sum((r) => r.previousMinutes),
        passRate: mean((r) => r.passRate),
        medianMinutes: mean((r) => r.medianMinutes),
        p90Minutes: mean((r) => r.p90Minutes),
        findings: sum((r) => r.findings),
        repos: list.sort((a, b) => b.minutes - a.minutes),
      }
    })
    .sort((a, b) => b.minutes - a.minutes)
}

const change = (now: number, was: number) =>
  Math.abs(now - was) < 0.5 ? '=' : `${now > was ? '▲ +' : '▼ −'}${int(Math.abs(now - was))}`

const cells = (r: CIRepoStats) => [
  int(r.runs),
  int(r.minutes),
  change(r.minutes, r.previousMinutes),
  percent(r.passRate),
  one(r.medianMinutes),
  one(r.p90Minutes),
  int(r.findings),
]

const SHOWN = 4

function Repos({ repos }: { repos: CIRepoStats[] }) {
  if (!repos.length) return null
  return (
    <Section title="Organizations and repositories" end={<span class="s m">by run-minutes</span>}>
      <Table
        head={[
          'Organization / repository',
          'Runs',
          'Minutes, est.',
          'Change',
          'Pass',
          'Median',
          'p90',
          'Findings',
        ]}
        rows={byOrg(repos).flatMap((o) => {
          const rest = o.repos.slice(SHOWN)
          return [
            [<b key="o">{o.org}</b>, ...cells(o)],
            ...o.repos.slice(0, SHOWN).map((r) => [
              <Link key="r" to={keep(`insights/ci/${r.repo}`)} class="sub">
                {r.repo.slice(o.org.length + 1)}
              </Link>,
              ...cells(r),
            ]),
            ...(rest.length
              ? [
                  [
                    <span key="m" class="sub m">
                      {o.org} / {rest.length} more
                    </span>,
                    int(rest.reduce((a, r) => a + r.runs, 0)),
                    int(rest.reduce((a, r) => a + r.minutes, 0)),
                    '',
                    '',
                    '',
                    '',
                    '',
                  ],
                ]
              : []),
          ]
        })}
      />
    </Section>
  )
}

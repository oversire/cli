import { errorText, get } from '../../api/client'
import type { CIStats } from '../../api/wire/ci-stats'
import type { RouteProps } from '../../shell/registry'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { DayBars, HBars, Table } from '../../ui/Charts'
import { Link } from '../../ui/Link'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { copy } from '../../ui/LogView'
import { Section } from '../../ui/Section'
import { toast } from '../../ui/toast'
import { day, delta, int, one, percent, periodText, plural, trigger } from './format'
import { ciStats, DaysSwitch, Frame, keep, OrgMenu, type Range, range, Tiles, useLive } from './frame'
import { NoHistory } from './overview'

export function CI({ params, query }: RouteProps) {
  const r = range(query)
  const stats = useLive(ciStats(r))
  const focus = params.repo ? `${params.org}/${params.repo}` : ''
  const s = stats.data.value
  const minutes = focus ? s?.repos.find((x) => x.repo === focus)?.minutes : s?.current.minutes
  return (
    <Frame
      title={s ? `${focus || 'CI'} used ${plural(Math.round(minutes ?? 0), 'minute')}, est.` : 'CI'}
      answer={s && periodText(s.days, s.previousDays ?? 0)}
      {...(focus ? { crumb: [{ to: keep('insights/ci'), label: 'CI' }] } : {})}
      actions={
        <>
          {focus && (
            <LinkButton to={keep('insights/ci')} small icon="x" title="Show all repositories">
              {focus}
            </LinkButton>
          )}
          <Button small icon="copy" disabled={!s} onClick={() => void copyReport(r)}>
            Copy report for AI
          </Button>
          <OrgMenu org={r.org} />
          <DaysSwitch days={r.days} />
        </>
      }
    >
      <Loaded of={stats}>
        {(s) => (s.current.runs || s.previous.runs ? <Numbers stats={s} focus={focus} /> : <NoHistory />)}
      </Loaded>
    </Frame>
  )
}

async function copyReport({ org, days }: Range) {
  try {
    const s = await get<CIStats>('/v1/ci/stats', { query: { days, org: org || undefined, report: 1 } })
    await copy(s.report ?? '')
    announce('The report is copied.')
    toast({ title: 'The report is copied', state: 'pass' })
  } catch (e) {
    toast({ title: 'Could not copy the report', body: errorText(e), state: 'fail' })
  }
}

const RESULTS: Record<string, string> = {
  success: '✓ Passed',
  cancelled: '✕ Cancelled',
  timed_out: '✕ Timed out',
  '': '◐ Running',
}

const runPath = (repo: string, id: string) => `run/${repo}/${id}`

function Numbers({ stats, focus }: { stats: CIStats; focus: string }) {
  const mine = <T extends { repo: string }>(list: T[]) =>
    focus ? list.filter((x) => x.repo === focus) : list
  const flaky = new Map<string, { repo: string; workflow: string; times: number; run: string }>()
  for (const f of mine(stats.failThenPass)) {
    const key = `${f.repo}|${f.workflow}`
    const was = flaky.get(key)
    flaky.set(key, { repo: f.repo, workflow: f.workflow, times: (was?.times ?? 0) + 1, run: f.failedRun })
  }
  const all = focus ? ' (all repositories)' : ''
  // The lists hold the top rows of all repositories. One repository can have no row in them.
  const none = focus ? `The list of all repositories has no run of ${focus}.` : 'No runs in this period.'
  const longest = mine(stats.longest)
  const workflows = mine(stats.workflows)
  return (
    <>
      <Totals stats={stats} focus={focus} />
      <div class="two-c">
        <Section title={`Run-minutes by trigger, est.${all}`}>
          {stats.byTrigger.length ? (
            <HBars
              label="Run-minutes by trigger"
              rows={stats.byTrigger.map((t) => ({
                key: t.event,
                label: trigger(t.event),
                value: t.minutes,
                text: `${int(t.minutes)} min`,
                note: plural(t.runs, 'run'),
              }))}
            />
          ) : (
            <p class="m">No runs in this period.</p>
          )}
        </Section>
        <DayBars
          title={`Runs for each 7 days${all}`}
          column="Runs"
          days={stats.weekly.map((w) => {
            const last = day(new Date(Date.parse(w.weekStart) + 6 * 86_400_000).toISOString())
            return {
              key: w.weekStart,
              label: `the week to ${last}`,
              when: `in the week to ${last}`,
              value: w.runs,
            }
          })}
          text={(v) => plural(v, 'run')}
          format={int}
        />
      </div>
      <Section title="Workflows by run-minutes">
        {workflows.length ? (
          <Table
            head={['Repository', 'Workflow', 'Trigger', 'Runs', 'Minutes, est.', 'Average', 'Failed']}
            rows={workflows.map((w) => [
              <Link key="r" to={keep(`insights/ci/${w.repo}`)}>
                {w.repo}
              </Link>,
              w.workflow,
              w.trigger
                .split(', ')
                .map((t) => trigger(t, true))
                .join(', '),
              int(w.runs),
              int(w.minutes),
              one(w.avgMinutes),
              int(w.failed),
            ])}
          />
        ) : (
          <p class="m">{none}</p>
        )}
      </Section>
      <div class="two-c">
        <Section title="Longest runs">
          {longest.length ? (
            <Table
              head={['Run', 'Trigger', 'Day', 'Result', 'Minutes, est.']}
              rows={longest.map((l) => [
                <Link key="r" to={runPath(l.repo, l.run)}>
                  {l.repo} · {l.workflow} #{l.number}
                </Link>,
                l.event ? trigger(l.event, true) : '—',
                l.at ? day(l.at) : '—',
                RESULTS[l.conclusion] ?? '✕ Failed',
                int(l.minutes),
              ])}
            />
          ) : (
            <p class="m">{none}</p>
          )}
        </Section>
        <Section title="Fail, then pass on the same commit" end={<span class="s m">flaky candidates</span>}>
          {flaky.size ? (
            <Table
              head={['Workflow', 'Times', 'Failed run']}
              rows={[...flaky.values()]
                .sort((a, b) => b.times - a.times)
                .map((f) => [
                  `${f.repo} · ${f.workflow}`,
                  plural(f.times, 'time'),
                  <Link key="r" to={runPath(f.repo, f.run)}>
                    Open
                  </Link>,
                ])}
            />
          ) : (
            <p class="m">No workflow failed and then passed on the same commit.</p>
          )}
        </Section>
      </div>
    </>
  )
}

const times = (median: number, p90: number) => `${one(median)} / ${one(p90)}`

function Totals({ stats, focus }: { stats: CIStats; focus: string }) {
  const { current: c, previous: p, runnerWait: w } = stats
  const known = (stats.previousDays ?? 0) > 0
  const spent = (now: number, was: number) => ({
    label: 'Run-minutes, est.',
    value: int(now),
    delta: known ? delta(now, was, { upIsBad: true }) : undefined,
  })
  if (focus) {
    const r = stats.repos.find((x) => x.repo === focus)
    if (!r) return <p class="empty">No runs in this period.</p>
    return (
      <Tiles
        tiles={[
          spent(r.minutes, r.previousMinutes),
          { label: 'Runs', value: int(r.runs) },
          { label: 'Pass rate', value: percent(r.passRate) },
          { label: 'Median / p90 minutes', value: times(r.medianMinutes, r.p90Minutes) },
          { label: 'Open findings', value: int(r.findings), to: keep('insights/findings') },
        ]}
      />
    )
  }
  const failed = Math.round(c.runs * c.failedRate)
  return (
    <Tiles
      tiles={[
        spent(c.minutes, p.minutes),
        {
          label: 'Release share',
          value: percent(stats.releaseShare),
          note: 'in release, deploy and dispatch workflows',
        },
        { label: 'Median / p90 minutes', value: times(c.medianMinutes, c.p90Minutes) },
        { label: 'Failed runs', value: int(failed), note: percent(c.failedRate) },
        {
          label: 'Reruns',
          value: int(c.reruns),
          ...(stats.rerunTop ? { note: `${int(stats.rerunTop.reruns)} in ${stats.rerunTop.repo}` } : {}),
        },
        {
          label: 'Runner wait, median minutes',
          value: one(w.medianSeconds / 60),
          ...(w.topRepo ? { note: `${w.topRepo} ${one((w.topRepoSeconds ?? 0) / 60)}` } : {}),
        },
      ]}
    />
  )
}

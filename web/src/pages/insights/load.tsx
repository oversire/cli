import { get } from '../../api/client'
import { resource } from '../../api/resource'
import type { VerifyBypass, VerifyBypassRow, VerifyRepoStats, VerifyStats } from '../../api/wire/verify-stats'
import type { RouteProps } from '../../shell/registry'
import { Bar } from '../../ui/Bar'
import { HourCells, Table } from '../../ui/Charts'
import { Facts } from '../../ui/Facts'
import { Loaded } from '../../ui/Loaded'
import { Section } from '../../ui/Section'
import { clock, delta, int, localTime, one, percent, plural, span } from './format'
import { DaysSwitch, Frame, OrgMenu, type Range, range, Tiles, useLive } from './frame'

const statsOf = ({ org, days }: Range) =>
  resource(
    `insights:load:${days}:${org}`,
    (signal) => get<VerifyStats>('/v1/verify/stats', { query: { days, org: org || undefined }, signal }),
    ['state/verify'],
  )

export function Load({ query }: RouteProps) {
  const r = range(query)
  const stats = useLive(statsOf(r))
  const s = stats.data.value
  return (
    <Frame
      title={s ? `Verify got ${plural(s.requests, 'test request')}.` : 'Test load'}
      answer={`The last ${r.days} days. The organization limits the requests and the repositories; the slots, hours and waits are of the machines.`}
      actions={
        <>
          <OrgMenu org={r.org} />
          <DaysSwitch days={r.days} />
        </>
      }
    >
      <Loaded of={stats}>
        {(s) =>
          s.requests ? <Numbers s={s} /> : <p class="empty">No test load yet. Verify runs give it.</p>
        }
      </Loaded>
    </Frame>
  )
}

const saved = (secs: number) => (secs >= 3600 ? `${one(secs / 3600).replace('.0', '')} h` : span(secs))

const PRESSURE = { normal: 'Normal', warn: '▲ Warning', critical: '▲ Critical' }

const MAPS: Record<string, string> = {
  swiftpm: 'SwiftPM graph',
  go: 'Go graph',
  cargo: 'Cargo graph',
  xcode: 'Xcode plans',
  npm: 'npm workspaces',
  node: 'npm workspaces',
}

function selected(r: VerifyRepoStats): string {
  if (!r.targets) return '—'
  return r.selected === undefined || r.selected >= r.targets ? 'all' : `${r.selected} of ${r.targets} targets`
}

function mapText(r: VerifyRepoStats): string {
  if (r.mapState === 'draft') return '● AI draft, not approved'
  return r.mapKind ? (MAPS[r.mapKind] ?? r.mapKind) : '—'
}

function Numbers({ s }: { s: VerifyStats }) {
  const part = (label: string, n: number) => (s.requests ? `${label} · ${percent(n / s.requests)}` : label)
  const w = s.waits
  return (
    <>
      <Tiles
        tiles={[
          {
            label: 'Test requests',
            value: int(s.requests),
            delta: delta(s.requests, s.previous.requests),
          },
          { label: part('Ran', s.ran), value: int(s.ran) },
          { label: part('Cached', s.cached), value: int(s.cached) },
          { label: 'Shared a run', value: int(s.shared) },
          { label: 'CI jobs covered', value: s.ciJobsCovered === undefined ? '—' : int(s.ciJobsCovered) },
          { label: 'Machine time saved, est.', value: saved(s.savedSeconds) },
        ]}
      />
      {s.bypass && <Bypass b={s.bypass} />}
      <div class="two-c">
        <Section title="Slots in use" end={<span class="s m">by machine, now</span>}>
          {s.slots.length ? (
            <ul class="gauges">
              {s.slots.map((m) => {
                const text = `${one(m.used).replace('.0', '')} of ${m.total}`
                const full = m.total > 0 && m.used >= m.total
                return (
                  <li key={m.machine}>
                    <span class="name cut">{m.machine}</span>
                    <span class="grow">
                      <Bar
                        label={`${m.machine}: ${text}`}
                        parts={[
                          {
                            percent: m.total ? (m.used / m.total) * 100 : 0,
                            ...(full ? { state: 'warn' as const } : {}),
                          },
                        ]}
                      />
                    </span>
                    <span class="s m num">
                      {text}
                      {full && ', full'}
                    </span>
                  </li>
                )
              })}
            </ul>
          ) : (
            <p class="m">No machine gave its slots.</p>
          )}
        </Section>
        <Section title="Waits in the queue">
          <Facts
            items={[
              { term: 'Median wait for a slot', value: clock(w.medianSeconds) },
              { term: 'p90 wait', value: clock(w.p90Seconds) },
              { term: 'Runs that waited over 5 min', value: int(w.over5min) },
              {
                term: 'Peak at the same time',
                value: `${plural(w.peakQueue, 'request')}${w.peakAt ? ` · ${localTime(w.peakAt)}` : ''}`,
              },
              ...(w.memoryPressure ? [{ term: 'Memory pressure', value: PRESSURE[w.memoryPressure] }] : []),
            ]}
          />
        </Section>
      </div>
      <HourCells
        title="Requests by hour, all organizations"
        values={s.byHour}
        text={(v) => plural(v, 'request')}
      />
      <Section title="By repository">
        <Table
          head={['Repository', 'Requests', 'Cached', 'Median run', 'Selected', 'Map']}
          rows={s.repos.map((r) => [
            r.repo,
            int(r.requests),
            percent(r.cachedRate),
            clock(r.medianSeconds),
            selected(r),
            mapText(r),
          ])}
        />
      </Section>
    </>
  )
}

function Bypass({ b }: { b: VerifyBypass }) {
  const runs = b.verified + b.local
  const table = (title: string, first: string, rows: VerifyBypassRow[]) =>
    rows.length > 0 && (
      <Section title={title}>
        <Table
          head={[first, 'Verify', 'Local', 'Escapes', 'Git hooks', 'Refused', 'Not seen']}
          rows={rows
            .slice(0, 5)
            .map((r) => [
              r.name || 'No repository',
              int(r.verified),
              int(r.local),
              int(r.escapes),
              int(r.hookBypasses ?? 0),
              int(r.refused),
              int(r.unseenTurns),
            ])}
        />
      </Section>
    )
  return (
    <>
      <Section title="Verify or local" end={<span class="s m">agents, from the hooks</span>}>
        <Facts
          items={[
            {
              term: 'Through Verify',
              value: runs ? `${int(b.verified)} of ${int(runs)} · ${percent(b.verified / runs)}` : '—',
            },
            { term: 'Local runs', value: int(b.local) },
            { term: 'Escapes', value: int(b.escapes) },
            { term: 'Git hooks skipped', value: int(b.hookBypasses ?? 0) },
            { term: 'Refused by the gate', value: int(b.refused) },
            {
              term: 'Turns the hooks did not see',
              value: b.unseenTurns ? `▲ ${int(b.unseenTurns)}` : '0',
            },
          ]}
        />
      </Section>
      {table('By agent', 'Agent', b.agents)}
      {table('By repository, agents', 'Repository', b.repos)}
    </>
  )
}

import { get } from '../../api/client'
import { resource } from '../../api/resource'
import type { AgentAccount, AgentAccountsPage, AgentLimitWindow } from '../../api/wire/agent-account'
import type { TokenUsagePage } from '../../api/wire/token-usage'
import type { EpicRow, ItemList, ProjectList } from '../../api/wire/work'
import type { RouteProps } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { Bar } from '../../ui/Bar'
import { HBars, StackedBars, Table } from '../../ui/Charts'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Section } from '../../ui/Section'
import { Segmented } from '../../ui/Segmented'
import { Select } from '../../ui/Select'
import type { StatusKind } from '../../ui/StatusGlyph'
import { day, int, localTime, plural, tokens, usd } from './format'
import { DaysSwitch, Frame, range, readAction, Tiles, useLive } from './frame'
import {
  amount,
  type Bar as Card,
  costText,
  dayKey,
  figures,
  type Measure,
  type Names,
  type Pages,
  period,
  type Segment,
  type TopRow,
} from './usage'

const SEGMENTS: Segment[] = ['model', 'phase', 'project', 'account']

type Filter = { days: 7 | 30; project: string; machine: string; segment: Segment }

const zone = () => Intl.DateTimeFormat().resolvedOptions().timeZone

async function loadPages({ days, project, machine, segment }: Filter, signal: AbortSignal) {
  const tz = zone()
  const p = period(days, dayKey(new Date(), tz))
  const read = (by: string, o: { since?: string; until?: string; limit?: number } = {}) =>
    get<TokenUsagePage>('/v1/usage', {
      query: {
        by: by || undefined,
        project: project || undefined,
        machine: machine || undefined,
        cost: 1,
        tz,
        since: p.since,
        until: p.until,
        ...o,
      },
      signal,
    })
  const [byDay, byProject, byPhase, account, item, epicItem, epic, scope, before] = await Promise.all([
    read(`day,${segment}`, { limit: 1000 }),
    read('project'),
    read('phase'),
    read('account'),
    read('item', { limit: 10 }),
    read('epic,item', { limit: 1000 }),
    read('epic', { limit: 11 }),
    read('scope'),
    p.before ? read('', p.before) : undefined,
  ])
  const pages: Pages = {
    day: byDay,
    project: byProject,
    phase: byPhase,
    account,
    item,
    epicItem,
    epic,
    scope,
    ...(before ? { before } : {}),
  }
  return { pages, keys: p.keys }
}

const usageOf = (f: Filter) =>
  resource(
    `insights:usage:${f.days}:${f.project}:${f.machine}:${f.segment}`,
    (signal) => loadPages(f, signal),
    [],
  )

// The titles of the projects, items and epics. A part that fails gives the keys.
const titles = resource(
  'insights:titles',
  async (signal) => {
    const [projects, items, epics] = await Promise.all([
      readAction<ProjectList>('project.list', {}, signal).catch(() => undefined),
      readAction<ItemList>('item.list', {}, signal).catch(() => undefined),
      readAction<EpicRow[]>('epic.list', {}, signal).catch(() => undefined),
    ])
    return {
      projects: new Map(projects?.projects.map((p) => [p.identifier, p.name])),
      items: new Map(items?.items.map((i) => [i.key, i.title])),
      epics: new Map(epics?.flatMap((e) => [e.eventKey, e.shortId].map((k) => [k, e]))),
    }
  },
  ['state/feed'],
)

const accounts = resource(
  'insights:accounts',
  (signal) => get<AgentAccountsPage>('/v1/agent-accounts', { signal }),
  ['state/store'],
)

// The machines that sent rows.
const machines = resource(
  'insights:machines',
  (signal) => get<TokenUsagePage>('/v1/usage', { query: { by: 'machine', tz: zone() }, signal }),
  [],
)

const cap = (s: string) => s.charAt(0).toUpperCase() + s.slice(1)

// The label of a defined account, also for an observed account that links to it. Else the id.
function accountName(page: AgentAccountsPage | undefined, id: string): string {
  const linked = page?.accounts.find((a) => a.id === id)?.defined
  const def = page?.defined?.find((d) => d.def.id === id || d.def.id === linked)?.def
  if (!def) return id
  return def.label || `${cap(def.harness)} · ${cap(def.id.slice(def.id.indexOf(':') + 1))}`
}

export function Usage({ query }: RouteProps) {
  const filter: Filter = {
    days: range(query).days,
    project: query.get('project') ?? '',
    machine: query.get('machine') ?? '',
    segment: SEGMENTS.find((s) => s === query.get('stack')) ?? 'model',
  }
  const usage = useLive(usageOf(filter))
  const known = useLive(titles).data.value
  const limits = useLive(accounts)
  const sent = useLive(machines).data.value
  const near =
    limits.data.value?.accounts.filter((a) =>
      a.limits?.windows.some((w) => w.level === 'high' || w.level === 'reached'),
    ).length ?? 0
  const title = !limits.data.value
    ? 'Usage'
    : near
      ? `${plural(near, 'account')} near a limit.`
      : 'No account is near its limit.'
  return (
    <Frame
      title={title}
      answer={`Tokens and est. cost of the last ${filter.days} days, in your time zone.`}
      actions={
        <>
          <Picker
            label="Project"
            all="All projects"
            param="project"
            value={filter.project}
            options={[...(known?.projects ?? [])].map(([value, label]) => ({ value, label }))}
          />
          <Picker
            label="Machine"
            all="All machines"
            param="machine"
            value={filter.machine}
            options={(sent?.groups ?? []).flatMap((g) =>
              g.key.machine ? [{ value: g.key.machine, label: g.key.machine }] : [],
            )}
          />
          <DaysSwitch days={filter.days} />
        </>
      }
    >
      <Section
        title="Limits"
        end={
          <Link to="settings/agents/accounts" class="s m">
            Accounts
          </Link>
        }
      >
        <Loaded of={limits}>{(page) => <Limits page={page} />}</Loaded>
      </Section>
      <Loaded of={usage}>
        {({ pages, keys }) => {
          if (!pages.day.total.messages && !pages.day.groups.length)
            return (
              <p class="empty">
                No token usage in the last {filter.days} days
                {filter.project || filter.machine ? ' for this filter' : ''}.
              </p>
            )
          const names: Names = {
            project: (k) => known?.projects.get(k) ?? k,
            item: (k) => known?.epics.get(k)?.title ?? known?.items.get(k) ?? k,
            account: (id) => accountName(limits.data.value, id),
          }
          const wanted: Measure = query.get('show') === 'cost' ? 'cost' : 'tokens'
          const f = figures(
            { days: filter.days, keys, segment: filter.segment, measure: wanted },
            pages,
            names,
          )
          return (
            <Figures
              figures={f}
              segment={filter.segment}
              path={(key) => {
                const epic = known?.epics.get(key)
                return epic ? `epic/${epic.project}/${epic.id}/usage` : `item/${key}/usage`
              }}
            />
          )
        }}
      </Loaded>
    </Frame>
  )
}

type PickerProps = {
  label: string
  all: string
  param: string
  value: string
  options: { value: string; label: string }[]
}

function Picker({ label, all, param, value, options }: PickerProps) {
  // A value of the URL stays, also before the options load.
  const missing = value && !options.some((o) => o.value === value) ? [{ value, label: value }] : []
  return (
    <Select
      aria-label={label}
      value={value}
      options={[{ value: '', label: all }, ...options, ...missing]}
      onChange={(e) => setQuery({ [param]: e.currentTarget.value || undefined })}
    />
  )
}

const WINDOWS = { five_hour: '5 hours', daily: 'Day', weekly: 'Week', monthly: 'Month' }
const LEVELS: Partial<Record<AgentLimitWindow['level'], { state: StatusKind; word: string }>> = {
  warn: { state: 'warn', word: 'near the limit' },
  high: { state: 'warn', word: 'near the limit' },
  reached: { state: 'fail', word: 'at the limit' },
}

function windowName(w: AgentLimitWindow): string {
  const name = w.key === 'custom' ? `${int(w.minutes / 60)} hours` : WINDOWS[w.key]
  return w.scope ? `${name}, ${w.scope}` : name
}

function Limits({ page }: { page: AgentAccountsPage }) {
  const shown = page.accounts.filter((a) => a.limits?.windows.length)
  if (!shown.length) return <p class="m">No account has a limit reading.</p>
  return (
    <ul class="limits">
      {shown.map((a: AgentAccount) => (
        <li key={a.id}>
          <p>
            <b>{accountName(page, a.id)}</b>
            {a.plan && <span class="m"> {a.plan}</span>}
          </p>
          <div class="windows">
            {a.limits?.windows.map((w) => {
              const level = LEVELS[w.level]
              const used = `${windowName(w)}: ${Math.round(w.usedPercent)}% used`
              return (
                <div key={`${w.key}:${w.scope ?? ''}`}>
                  <Bar
                    label={used}
                    parts={[{ percent: w.usedPercent, ...(level ? { state: level.state } : {}) }]}
                  />
                  <p class="s m">
                    {used}
                    {level && <span class={level.state}>, {level.word}</span>}
                    {w.resetsAt && `. Resets ${localTime(w.resetsAt)}.`}
                  </p>
                </div>
              )
            })}
          </div>
        </li>
      ))}
    </ul>
  )
}

type FiguresProps = {
  figures: ReturnType<typeof figures>
  segment: Segment
  path(key: string): string
}

function Figures({ figures: f, segment, path }: FiguresProps) {
  const format = f.measure === 'cost' ? usd : (x: number) => tokens(Math.round(x))
  const cards = (title: string, list: Card[], empty?: string) => (
    <Section title={title}>
      <HBars
        label={title}
        rows={list.map((c) => ({
          key: c.key,
          label: c.name,
          value: amount(c, f.measure),
          text: !c.tokens && empty ? empty : f.measure === 'cost' ? costText(c.cost) : tokens(c.tokens),
        }))}
      />
    </Section>
  )
  return (
    <>
      <Tiles tiles={f.tiles} />
      <StackedBars
        title={f.measure === 'cost' ? 'Est. cost each day' : 'Tokens each day'}
        end={
          <>
            {f.hasCost && (
              <Segmented
                label="Show"
                value={f.measure}
                options={[
                  { value: 'tokens', label: 'Tokens' },
                  { value: 'cost', label: 'Cost' },
                ]}
                onChange={(v) => setQuery({ show: v === 'cost' ? v : undefined })}
              />
            )}
            <Select
              aria-label="Stack by"
              value={segment}
              options={SEGMENTS.map((s) => ({ value: s, label: `By ${s}` }))}
              onChange={(e) => {
                const v = e.currentTarget.value
                setQuery({ stack: v === 'model' ? undefined : v })
              }}
            />
          </>
        }
        series={f.series}
        days={f.days.map((d) => ({ ...d, label: day(d.key) }))}
        format={format}
      />
      <div class="two-c">
        {cards('By project', f.projects)}
        {cards('By phase', f.phases, 'none yet')}
        {cards('By account', f.accounts)}
      </div>
      <Top rows={f.top} path={path} />
    </>
  )
}

function Top({ rows, path }: { rows: TopRow[]; path(key: string): string }) {
  if (!rows.length) return null
  return (
    <Section title="Largest epics and items">
      <Table
        head={['Item', 'Kind', 'Agents', 'Tokens', 'Epic work', 'Est. cost']}
        rows={rows.map((r) => [
          <Link key="r" to={path(r.key)}>
            {r.title === r.key ? r.key : `${r.key} · ${r.title}`}
          </Link>,
          r.kind,
          r.agents ?? '—',
          tokens(r.tokens),
          r.epicWork ?? '—',
          costText(r.cost),
        ])}
      />
    </Section>
  )
}

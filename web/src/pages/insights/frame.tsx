import type { ComponentChildren } from 'preact'
import { useEffect } from 'preact/hooks'
import { ApiError, get, send } from '../../api/client'
import { type Resource, resource } from '../../api/resource'
import type { AppCallResult } from '../../api/wire/app-call'
import type { CIStats } from '../../api/wire/ci-stats'
import type { VerifyFindingsPage } from '../../api/wire/verify-finding'
import { current, setQuery } from '../../shell/router'
import { Link } from '../../ui/Link'
import { NavTabs } from '../../ui/NavTabs'
import { PageHead } from '../../ui/PageHead'
import { Pane } from '../../ui/Pane'
import { Segmented } from '../../ui/Segmented'
import { Select } from '../../ui/Select'
import type { Delta } from './format'
import './insights.css'

export type Range = { org: string; days: 7 | 30 }

export const range = (query: URLSearchParams): Range => ({
  org: query.get('org') ?? '',
  days: query.get('days') === '30' ? 30 : 7,
})

export const ciStats = ({ org, days }: Range): Resource<CIStats> =>
  resource(
    `insights:ci:${days}:${org}`,
    (signal) => get<CIStats>('/v1/ci/stats', { query: { days, org: org || undefined }, signal }),
    ['state/feed'],
  )

// The counts of the findings by state. They hold for all states, so one finding is enough.
export const findingCounts = (org: string): Resource<VerifyFindingsPage> =>
  resource(
    `insights:counts:${org}`,
    (signal) =>
      get<VerifyFindingsPage>('/v1/verify/findings', {
        query: { limit: 1, org: org || undefined },
        signal,
      }),
    ['kind/verify.finding.*', 'state/findings'],
  )

// Keeps a shared resource live while the view is mounted.
export function useLive<T>(r: Resource<T>): Resource<T> {
  useEffect(() => r.use(), [r])
  return r
}

// Reads with an entry of the action table. A refusal is an error.
export async function readAction<T>(id: string, args: Record<string, unknown> = {}, signal?: AbortSignal) {
  const r = await get<AppCallResult>(`/v1/actions/${id}`, {
    query: { args: JSON.stringify(args) },
    ...(signal ? { signal } : {}),
  })
  if (r.status !== 'ok') throw new ApiError(0, r.summary)
  return r.data as T
}

// Runs a change of the action table. A refusal is an error.
export async function act(id: 'finding.rank' | 'finding.fix', args: Record<string, unknown>) {
  const r = await send<AppCallResult>('POST', `/v1/actions/${id}`, { args })
  if (r.status !== 'ok') throw new Error(r.summary)
  return r
}

const TABS = [
  ['insights', 'Overview'],
  ['insights/ci', 'CI'],
  ['insights/load', 'Test load'],
  ['insights/findings', 'Findings'],
  ['insights/usage', 'Usage'],
] as const

// A path of Insights with the organization and the period of this page.
export function keep(path: string): string {
  const shared = new URLSearchParams()
  for (const key of ['org', 'days']) {
    const v = current.value.query.get(key)
    if (v) shared.set(key, v)
  }
  return shared.size ? `${path}?${shared}` : path
}

function Tabs({ found }: { found: number | undefined }) {
  const { path, query } = current.value
  const under = (t: string) => (t === 'insights' ? path === t : path === t || path.startsWith(`${t}/`))
  const tabs = TABS.map(([to, label]) => ({
    // The tab of this page keeps the full URL, so it shows as current.
    to: under(to) ? `${path}${query.size ? `?${query}` : ''}` : keep(to),
    label,
    ...(to === 'insights/findings' && found !== undefined ? { count: found } : {}),
  }))
  return <NavTabs label="Insights" tabs={tabs} />
}

type FrameProps = {
  title: string // the answer of the tab, else its name
  answer?: ComponentChildren
  actions?: ComponentChildren
  crumb?: { to: string; label: string }[]
  tools?: ComponentChildren // the filter row, which stays
  children: ComponentChildren
}

export function Frame({ title, answer, actions, crumb, tools, children }: FrameProps) {
  const counts = useLive(findingCounts(''))
  return (
    <div class="pg fix ins">
      <PageHead title={title} answer={answer} actions={actions} {...(crumb ? { crumb } : {})} />
      <Tabs found={counts.data.value?.counts?.new} />
      {tools && <div class="tools">{tools}</div>}
      <Pane>{children}</Pane>
    </div>
  )
}

// The organization menu. The CI history of 30 days names the organizations.
export function OrgMenu({ org }: { org: string }) {
  const all = useLive(ciStats({ org: '', days: 30 }))
  const names = [...new Set([...(all.data.value?.repos.map((r) => r.org) ?? []), ...(org ? [org] : [])])]
  return (
    <Select
      aria-label="Organization"
      value={org}
      options={[
        { value: '', label: 'All organizations' },
        ...names.sort().map((n) => ({ value: n, label: n })),
      ]}
      onChange={(e) => setQuery({ org: e.currentTarget.value || undefined })}
    />
  )
}

export function DaysSwitch({ days }: { days: 7 | 30 }) {
  return (
    <Segmented
      label="Period"
      value={String(days)}
      options={[
        { value: '7', label: '7 days' },
        { value: '30', label: '30 days' },
      ]}
      onChange={(v) => setQuery({ days: v === '30' ? v : undefined })}
    />
  )
}

export type Tile = { label: string; value: string; note?: string; delta?: Delta | undefined; to?: string }

export function Tiles({ tiles }: { tiles: Tile[] }) {
  return (
    <div class="tiles">
      {tiles.map((t) => {
        const body = (
          <>
            <span class="s m">{t.label}</span>
            <span class="big">{t.value}</span>
            {t.delta && (
              <span class={`s ${t.delta.tone ?? 'm'}`}>
                <span aria-hidden="true">{t.delta.text}</span>
                <span class="sr">{t.delta.spoken}</span>
              </span>
            )}
            {t.note && <span class="s m under">{t.note}</span>}
          </>
        )
        return t.to ? (
          <Link key={t.label} to={t.to}>
            {body}
          </Link>
        ) : (
          <div key={t.label}>{body}</div>
        )
      })}
    </div>
  )
}

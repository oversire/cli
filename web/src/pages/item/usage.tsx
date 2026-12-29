// The Usage tab: the cost, the agent time, the turns and the tokens of the item, for each model.
import { get, type Query } from '../../api/client'
import { useResource } from '../../api/resource'
import { tokenTotal } from '../../api/usage'
import type { TokenUsageGroup, TokenUsagePage, TokenUsageTotal } from '../../api/wire/token-usage'
import type { RouteProps } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { Bar } from '../../ui/Bar'
import { Loaded } from '../../ui/Loaded'
import { Section } from '../../ui/Section'
import { Select } from '../../ui/Select'
import { Switch } from '../../ui/Switch'
import { duration } from '../work-kit/item'
import { epicList } from '../work-kit/reads'
import { useEvents, useItem, useTime } from './data'
import { compact, epicShare, percent, usageSince } from './model'

const usage = (query: Query, signal: AbortSignal) => get<TokenUsagePage>('/v1/usage', { query, signal })

type Filter = { key: string; subs: boolean; account: string; since: string }

function useUsage({ key, subs, account, since }: Filter, by: string) {
  const query = { item: key, tree: subs ? 1 : undefined, account: account || undefined, since, by, cost: 1 }
  return useResource(`item.usage:${JSON.stringify(query)}`, (signal) => usage(query, signal), [`item/${key}`])
}

type Share = { total: TokenUsageTotal; members: number } | null | undefined

// The work on the epic itself, and the number of items that share it.
function useShare(filter: Filter, project: string, epic: { id: string; total: number } | undefined): Share {
  const { account, since } = filter
  return useResource(
    `item.share:${project}:${epic?.id}:${account}:${since}`,
    async (signal) => {
      if (!epic) return null
      const row = (await epicList({ project }, signal)).find((e) => e.id === epic.id)
      if (!row) return null
      const query = { item: row.eventKey, account: account || undefined, since, cost: 1 }
      return { total: (await usage(query, signal)).total, members: epic.total }
    },
    ['kind/turn.ended', 'kind/epic.*'],
  ).data.value
}

type NumbersProps = { total: TokenUsageTotal; share: Share; time: string; turns: number }

function Numbers({ total, share, time, turns }: NumbersProps) {
  const part = (amount: number) => (share ? epicShare(amount, share.members) : 0)
  const usd = (total.cost?.usd ?? 0) + part(share?.total.cost?.usd ?? 0)
  const tokens = tokenTotal(total.tokens) + (share ? Math.round(part(tokenTotal(share.total.tokens))) : 0)
  const cells = [
    [total.cost?.provisional ? 'Cost, estimate' : 'Cost', total.cost ? `$${usd.toFixed(2)}` : 'No price'],
    ['Agent time', time],
    ['Turns', String(turns)],
    ['Tokens', compact(tokens)],
  ]
  return (
    <dl class="it-numbers">
      {cells.map(([term, value]) => (
        <div key={term}>
          <dt class="s m">{term}</dt>
          <dd class="it-big">{value}</dd>
        </div>
      ))}
    </dl>
  )
}

function Models({ groups }: { groups: TokenUsageGroup[] }) {
  const all = groups.reduce((sum, g) => sum + tokenTotal(g.tokens), 0)
  return (
    <Section title="Models">
      <ul class="it-list">
        {groups.map((g) => {
          const tokens = tokenTotal(g.tokens)
          const model = g.key.model || 'Unknown model'
          const text = `${model}: ${compact(tokens)} tokens${g.cost ? `, $${g.cost.usd.toFixed(2)}` : ''}`
          return (
            <li key={model}>
              <p class="s">{text}</p>
              <Bar label={text} parts={[{ percent: percent(tokens, all) }]} />
            </li>
          )
        })}
      </ul>
    </Section>
  )
}

export function UsageTab({ params, query }: RouteProps) {
  const key = params.key ?? ''
  const item = useItem(key).data.value
  const subs = query.get('subs') !== '0'
  const account = query.get('account') ?? ''
  const shared = query.get('share') === '1'
  const filter = { key, subs, account, since: usageSince(item?.createdAt, new Date()) }
  const models = useUsage(filter, 'model')
  const accounts = useUsage({ ...filter, account: '' }, 'account').data.value
  const share = useShare(filter, item?.project ?? '', shared ? item?.epicInfo : undefined)
  const time = useTime(key, subs, '').data.value
  const events = useEvents(key).data.value
  const turns = events?.filter((e) => e.kind === 'turn.ended' && (subs || e.item === key)).length ?? 0
  const names = accounts?.groups.flatMap((g) => (g.key.account ? [g.key.account] : [])) ?? []

  return (
    <div class="it-main">
      <div class="f it-wrap">
        <Switch
          label="Sub-items"
          checked={subs}
          onChange={(on) => setQuery({ subs: on ? undefined : '0' })}
        />
        {item?.epicInfo && (
          <Switch
            label="Share of the epic"
            checked={shared}
            onChange={(on) => setQuery({ share: on ? '1' : undefined })}
          />
        )}
        <Select
          aria-label="Account"
          value={account}
          onChange={(e) => setQuery({ account: e.currentTarget.value || undefined })}
          options={[{ value: '', label: 'All accounts' }, ...names.map((a) => ({ value: a, label: a }))]}
        />
      </div>
      <Loaded
        of={models}
        empty={(page) => (page.groups.length || share ? undefined : `No token usage for ${key} yet.`)}
      >
        {(page) => (
          <>
            <Numbers total={page.total} share={share} time={duration(time?.activeMs ?? 0)} turns={turns} />
            <Models groups={page.groups} />
          </>
        )}
      </Loaded>
    </div>
  )
}

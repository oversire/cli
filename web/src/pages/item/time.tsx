// The Time tab: where the time of the agents went, the turns, and the sessions that have no item.
import { get } from '../../api/client'
import { useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { AgentSpanPage, AgentTimePage, AgentUntiedPage } from '../../api/wire/agent-span'
import type { RouteProps } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { Bar } from '../../ui/Bar'
import { Button } from '../../ui/Button'
import { Loaded } from '../../ui/Loaded'
import { Section } from '../../ui/Section'
import { Select } from '../../ui/Select'
import { Status } from '../../ui/Status'
import { Switch } from '../../ui/Switch'
import { dayTime, duration } from '../work-kit/item'
import { itemPath, pages, post, useItem, useTime } from './data'
import { active, percent, type Turn, timeParts, turnsOf } from './model'

const TURNS = 50

function Split({ page }: { page: AgentTimePage }) {
  const parts = timeParts(page)
  const all = parts.reduce((sum, p) => sum + p.ms, 0)
  const words = parts.map((p) => `${p.label} ${duration(p.ms)}`).join(', ')
  return (
    <>
      <p class="it-big">{duration(page.activeMs)} of agent time</p>
      <Bar label={words} parts={parts.map((p) => ({ percent: percent(p.ms, all), state: p.state }))} />
      <ul class="f it-wrap it-legend">
        {parts.map((p) => (
          <li key={p.id}>
            <Status state={p.state}>
              {p.label} {duration(p.ms)}
            </Status>
          </li>
        ))}
      </ul>
    </>
  )
}

function agentOptions(agents: AgentTimePage['agents']) {
  const names = new Map(
    agents.map((a) => [a.subagent || 'main', a.subagentType || a.subagent || 'Main agent']),
  )
  return [{ value: '', label: 'All agents' }, ...[...names].map(([value, label]) => ({ value, label }))]
}

function Turns({ turns }: { turns: Turn[] }) {
  if (!turns.length) return null
  return (
    <Section title="Turns" count={turns.length}>
      <ul class="it-list">
        {turns.slice(0, TURNS).map((t) => (
          <li key={t.id} class="f it-wrap">
            <span class="k">{dayTime(t.from)}</span>
            <span>
              Turn {t.turn}
              {t.subagent && ' of a subagent'}
            </span>
            <span class="grow" />
            <span class="s m">
              {duration(t.work)} of work{t.you ? `, ${duration(t.you)} of wait for you` : ''}
            </span>
          </li>
        ))}
      </ul>
      {turns.length > TURNS && <p class="s m">The list shows the {TURNS} newest turns.</p>}
    </Section>
  )
}

// The sessions that the daemon could not tie to an item. The user ties one to this item.
function Untied({ itemKey, changed }: { itemKey: string; changed(): void }) {
  const list = useResource('item.untied', (signal) => get<AgentUntiedPage>('/v1/spans/untied', { signal }), [
    'kind/session.*',
    'kind/turn.*',
    'kind/item.time_tied',
    'kind/item.time_untied',
  ])
  const sessions = list.data.value?.sessions ?? []
  if (!sessions.length || !canWrite.value) return null
  const tie = async (session: string) => {
    if (!(await post('/v1/spans/ties', { session, item: itemKey }))) return
    void list.reload()
    changed()
  }
  return (
    <details>
      <summary>Sessions with no item ({sessions.length})</summary>
      <ul class="it-list">
        {sessions.map((s) => (
          <li key={s.session} class="f it-wrap">
            <span class="k">{dayTime(s.first)}</span>
            <span>
              {s.harness}
              {s.repo ? ` in ${s.repo}` : ''}, {duration(active(s.time))}
            </span>
            <span class="grow" />
            <Button small onClick={() => void tie(s.session)}>
              Tie to this item
            </Button>
          </li>
        ))}
      </ul>
    </details>
  )
}

export function TimeTab({ params, query }: RouteProps) {
  const key = params.key ?? ''
  const item = useItem(key).data.value
  const subs = query.get('subs') !== '0'
  const agent = query.get('agent') ?? ''
  const time = useTime(key, subs, agent)
  // All agents, so the picker keeps each one while one is picked.
  const all = useTime(key, subs, '').data.value
  const filter = { tree: subs ? 1 : undefined, agent: agent || undefined }
  const spans = useResource(
    `item.spans:${key}:${subs}:${agent}`,
    async (signal) =>
      (await pages<AgentSpanPage>(itemPath(key, '/spans'), filter, signal)).flatMap((p) => p.spans),
    [`item/${key}`],
  ).data.value
  const changed = () => void time.reload()

  return (
    <div class="it-main">
      <div class="f it-wrap">
        {!!item?.subItems.length && (
          <Switch
            label="Sub-items"
            checked={subs}
            onChange={(on) => setQuery({ subs: on ? undefined : '0' })}
          />
        )}
        <Select
          aria-label="Agent"
          value={agent}
          onChange={(e) => setQuery({ agent: e.currentTarget.value || undefined })}
          options={agentOptions(all?.agents ?? [])}
        />
      </div>
      <Loaded of={time} empty={(page) => (page.activeMs ? undefined : `No agent time for ${key} yet.`)}>
        {(page) => <Split page={page} />}
      </Loaded>
      <Turns turns={turnsOf(spans ?? [])} />
      <Untied itemKey={key} changed={changed} />
    </div>
  )
}

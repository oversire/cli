// The tab "Usage" of an epic: the cost or the tokens by day, model, item and phase.
import { setQuery } from '../../shell/router'
import { Columns, Legend, Table, useMarks } from '../../ui/Charts'
import { Link } from '../../ui/Link'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { Pane } from '../../ui/Pane'
import { Segmented } from '../../ui/Segmented'
import { StatusGlyph } from '../../ui/StatusGlyph'
import { withEpic } from './body'
import { useUsage } from './data'
import { count, money } from './model'
import { Card, Split, Tiles } from './parts'
import { KINDS, type UsageFigures, usageFigures } from './usageModel'

const sum = (values: number[]) => values.reduce((a, b) => a + b, 0)
const whole = (n: number) => n.toLocaleString('en-US')
const names = (list: string[]) =>
  list.length > 1 ? `${list.slice(0, -1).join(', ')} and ${list.at(-1)}` : (list[0] ?? '')
const writer = (f: UsageFigures) => (f.show === 'cost' ? money : count)

function Days({ f }: { f: UsageFigures }) {
  const format = writer(f)
  const marks = useMarks(f.days.map((d) => sum(d.parts)))
  const title = f.show === 'cost' ? 'Cost by day' : 'Tokens by day'
  return (
    <Card title={title} legend={<Legend series={f.phases} />}>
      <Columns label={title} series={f.phases} days={f.days} format={format} marks={marks} />
      <div class="sr">
        <Table
          head={['Day', ...f.phases.map((p) => p.name), 'Total']}
          rows={f.days.map((d) => [d.label, ...d.parts.map(format), format(sum(d.parts))])}
        />
      </div>
    </Card>
  )
}

function Models({ f }: { f: UsageFigures }) {
  const format = writer(f)
  const drawn = f.models.filter((m) => m.value > 0)
  const max = Math.max(0, ...drawn.map((m) => m.value))
  const marks = useMarks(drawn.map((m) => m.value))
  return (
    <Card title="By model" legend={<Legend series={KINDS} />}>
      {f.models.map((m) => (
        <div key={m.id} class="ep-model">
          <div class="f">
            <b class="grow">{m.name}</b>
            <span>{f.show === 'cost' && !m.priced ? 'No price' : format(m.value)}</span>
          </div>
          <Split
            bare
            name={m.name}
            max={max}
            mark={(label) => marks.mark(drawn.indexOf(m), label)}
            parts={KINDS.map((k, i) => ({
              value: m.parts[i] ?? 0,
              series: k,
              text: `${k.name} ${format(m.parts[i] ?? 0)}`,
            }))}
          />
        </div>
      ))}
      {marks.tip}
    </Card>
  )
}

function Items({ f, epicKey }: { f: UsageFigures; epicKey: string }) {
  const format = writer(f)
  const drawn = f.items.filter((i) => i.value > 0)
  const max = drawn[0]?.value ?? 0
  const marks = useMarks(drawn.map((i) => i.value))
  return (
    <Card title="By item and phase">
      <table class="ep-plain ep-items">
        <tbody>
          {f.items.map((item) => {
            const name = item.key === epicKey ? 'The epic itself' : item.key
            return (
              <tr key={item.key}>
                <th scope="row">
                  {item.key === epicKey ? (
                    name
                  ) : (
                    <Link class="k" to={`item/${item.key}`}>
                      {name}
                    </Link>
                  )}
                </th>
                <td>
                  <Split
                    name={name}
                    max={max}
                    mark={(label) => marks.mark(drawn.indexOf(item), label)}
                    parts={f.phases.map((p, i) => ({
                      value: item.parts[i] ?? 0,
                      series: p,
                      text: `${p.name} ${format(item.parts[i] ?? 0)}`,
                    }))}
                  />
                </td>
                <td class="num">
                  <b>{f.show === 'cost' && !item.value ? 'No price' : format(item.value)}</b>
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
      {f.others && <p class="s m">{f.others}</p>}
      {marks.tip}
    </Card>
  )
}

// The columns of the price table: the kinds, from input to cache read.
const COLUMNS = KINDS.map((kind, at) => ({ kind, at })).reverse()

function Prices({ f }: { f: UsageFigures }) {
  return (
    <Card title="Tokens and prices">
      <div class="ep-wide">
        <table class="ep-plain ep-lines">
          <thead>
            <tr>
              <th scope="col">Model</th>
              {COLUMNS.map((c) => (
                <th key={c.at} scope="col" class="num">
                  {c.kind.name}
                </th>
              ))}
              <th scope="col" class="num">
                Total
              </th>
            </tr>
          </thead>
          <tbody>
            {f.models.map((m) => (
              <tr key={m.id}>
                <th scope="row">{m.name}</th>
                {COLUMNS.map((c) => (
                  <td key={c.at} class="num">
                    {count(m.tokens[c.at] ?? 0)}
                    <div class="s m">{m.priced && money(m.usd[c.at] ?? 0)}</div>
                  </td>
                ))}
                <td class="num">
                  <b>{count(m.totalTokens)}</b>
                  <div class="s m">{m.priced ? money(m.totalUsd) : 'No price'}</div>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </Card>
  )
}

function NoPrice({ f }: { f: UsageFigures }) {
  const some = f.unpriced.length > 1 ? 'these models' : 'this model'
  return (
    <div class="note ep-noprice">
      <StatusGlyph state="warn" />
      <span class="grow">
        <b>No price for {names(f.unpriced)}.</b>{' '}
        {f.priced
          ? `The cost does not include ${some}.`
          : 'OverSire shows no cost until it has a price for each model.'}
      </span>
      <LinkButton small to="settings/agents/prices">
        Add the prices
      </LinkButton>
    </div>
  )
}

export const Usage = withEpic(function UsageBody({ view, query }) {
  const model = useUsage(view, 'model')
  const dayPhase = useUsage(view, 'day,phase')
  const itemPhase = useUsage(view, 'item,phase')
  const scope = useUsage(view, 'scope')
  const pages = {
    model: model.data.value,
    dayPhase: dayPhase.data.value,
    itemPhase: itemPhase.data.value,
    scope: scope.data.value,
  }
  if (!pages.model || !pages.dayPhase || !pages.itemPhase || !pages.scope) {
    const waits = [model, dayPhase, itemPhase, scope].find((r) => !r.data.value) ?? model
    return (
      <Pane>
        <Loaded of={waits}>{() => <p />}</Loaded>
      </Pane>
    )
  }
  if (!pages.model.groups.length)
    return (
      <Pane>
        <p class="empty">No usage data for this epic.</p>
      </Pane>
    )
  const f = usageFigures(
    { model: pages.model, dayPhase: pages.dayPhase, itemPhase: pages.itemPhase, scope: pages.scope },
    view.members,
    view.eventKey,
    query.get('show') === 'tokens' ? 'tokens' : 'cost',
  )
  const t = f.tiles
  return (
    <>
      <div class="tools">
        <Segmented
          label="Show"
          value={f.show}
          options={[
            ...(f.priced ? [{ value: 'cost', label: 'Cost' }] : []),
            { value: 'tokens', label: 'Tokens' },
          ]}
          onChange={(v) => setQuery({ show: v === 'tokens' ? v : undefined })}
        />
        <span class="s m">
          {f.period}
          {f.priced && '. The cost is the price of the API, not your bill.'}
        </span>
      </div>
      <Pane class="ep-pane">
        <Loaded of={model}>
          {() => (
            <div class="ep-stack">
              {f.unpriced.length > 0 && <NoPrice f={f} />}
              <Tiles
                items={[
                  f.priced
                    ? { value: money(t.usd), label: 'cost at API prices' }
                    : { value: 'No price', label: 'cost', warn: true },
                  { value: count(t.tokens), label: 'tokens' },
                  { value: `${(t.cacheShare * 100).toFixed(1)}%`, label: 'of it from the cache' },
                  { value: whole(t.agents), label: 'agents' },
                  { value: whole(t.messages), label: 'messages' },
                ]}
              />
              <div class="ep-two">
                <Days f={f} />
                <Models f={f} />
              </div>
              <Items f={f} epicKey={view.eventKey} />
              <Prices f={f} />
            </div>
          )}
        </Loaded>
      </Pane>
    </>
  )
})

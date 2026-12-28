// The Timeline tab: one line for each item of the tree, the event rows with a source filter, and a comment field.
import { useState } from 'preact/hooks'
import type { Event } from '../../api/wire/event'
import type { RouteProps } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { Button } from '../../ui/Button'
import { Facts } from '../../ui/Facts'
import { Lane } from '../../ui/Lane'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Segmented } from '../../ui/Segmented'
import { Tag } from '../../ui/Tag'
import { dayTime, duration } from '../work-kit/item'
import { read } from '../work-kit/reads'
import { useEvents } from './data'
import { lanes, SOURCES, type Source, sourceOf } from './model'
import { CommentBox } from './text'

type History = {
  entries: { at: string; actor: string | null; text: string; itemKey: string }[]
  historyNote?: string
}

type Entry = {
  id: string
  at: string
  actor: string
  text: string
  item: string
  source: Source
  row?: Event // none: an entry of the tracker history
}

const ofEvent = (e: Event): Entry => ({
  id: e.id,
  at: e.at,
  actor: e.actor,
  text: e.summary,
  item: e.item ?? '',
  source: sourceOf(e.kind),
  row: e,
})

function Lanes({ itemKey, events }: { itemKey: string; events: Event[] }) {
  const { from, to, rows } = lanes(itemKey, events, Date.now())
  if (!rows.length) return null
  return (
    <div>
      <p class="s m">{duration(to - from)} from the first event to now</p>
      {rows.map((r) => {
        const count = (kind: string) => r.spans.filter((s) => s.kind === kind).length
        const label = `${r.key}: ${count('work')} turns, ${count('wait')} waits, ${count('other')} other events`
        return (
          <div key={r.key} class="it-lane">
            <Link to={`item/${r.key}/activity`} class="k">
              {r.key}
            </Link>
            <span class="grow">
              <Lane label={label} spans={r.spans} from={from} to={to} />
            </span>
          </div>
        )
      })}
    </div>
  )
}

function details(row: Event) {
  const facts = [
    ['Kind', row.kind],
    ['Actor', `${row.actor} (${row.actorType})`],
    ['Machine', row.machine],
    ['Repo', row.repo],
    ...Object.entries(row.payload ?? {}).map(([k, v]) => [k, typeof v === 'string' ? v : JSON.stringify(v)]),
  ]
  return facts.flatMap(([term, value]) => (term && value ? [{ term, value }] : []))
}

function EventLine({ entry, itemKey }: { entry: Entry; itemKey: string }) {
  const [open, setOpen] = useState(false)
  const { row } = entry
  const line = (
    <>
      <span class="k">{dayTime(entry.at)}</span>
      {entry.item && entry.item !== itemKey && <span class="k">{entry.item}</span>}
      <span class="grow">{entry.text}</span>
      <Tag>{SOURCES.find((s) => s.value === entry.source)?.label}</Tag>
      <span class="s m">{entry.actor}</span>
    </>
  )
  if (!row) return <li class="it-event f">{line}</li>
  return (
    <li>
      <button type="button" class="it-event f" aria-expanded={open} onClick={() => setOpen(!open)}>
        {line}
      </button>
      {open && <Facts items={details(row)} />}
    </li>
  )
}

// The tracker history from before the first event row.
function useOlder(key: string) {
  const [older, setOlder] = useState<Entry[]>()
  const [note, setNote] = useState('')
  const load = async (first: string | undefined) => {
    try {
      const data = await read<History>('item.history', { key, limit: 200 })
      const found = data.entries.filter((e) => !first || Date.parse(e.at) < Date.parse(first))
      setOlder(
        found.map((e, i) => ({
          id: `history:${i}`,
          at: e.at,
          actor: e.actor ?? '',
          text: e.text,
          item: e.itemKey,
          source: 'tracker',
        })),
      )
      setNote(data.historyNote ?? (found.length ? '' : 'The tracker has no older change.'))
    } catch (err) {
      setNote(err instanceof Error ? err.message : String(err))
    }
  }
  return { older, note, load }
}

export function TimelineTab({ params, query }: RouteProps) {
  const key = params.key ?? ''
  const events = useEvents(key)
  const { older, note, load } = useOlder(key)
  const source = SOURCES.find((s) => s.value === query.get('source'))?.value ?? 'all'
  return (
    <div class="it-main">
      <CommentBox itemKey={key} sent={() => void events.reload()} />
      <Loaded of={events}>
        {(rows) => {
          const entries = [...rows.map(ofEvent), ...(older ?? [])]
            .filter((e) => source === 'all' || e.source === source)
            .sort((a, b) => Date.parse(b.at) - Date.parse(a.at))
          return (
            <>
              <Lanes itemKey={key} events={rows} />
              <Segmented
                label="Source"
                options={[...SOURCES]}
                value={source}
                onChange={(v) => setQuery({ source: v === 'all' ? undefined : v })}
              />
              <ul class="it-list">
                {entries.map((e) => (
                  <EventLine key={e.id} entry={e} itemKey={key} />
                ))}
              </ul>
              {!entries.length && <p class="empty">No event.</p>}
              {!older && (
                <div>
                  <Button kind="ghost" onClick={() => void load(rows[0]?.at)}>
                    Older tracker history
                  </Button>
                </div>
              )}
              {note && <p class="s m">{note}</p>}
            </>
          )
        }}
      </Loaded>
    </div>
  )
}

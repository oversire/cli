import { useLayoutEffect, useRef } from 'preact/hooks'
import { get } from '../../api/client'
import { resource, useResource } from '../../api/resource'
import type { EventPage } from '../../api/wire/event'
import type { RouteProps } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { Button } from '../../ui/Button'
import { Chips } from '../../ui/Chips'
import { Icon } from '../../ui/Icon'
import { IconButton } from '../../ui/IconButton'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { PageHead } from '../../ui/PageHead'
import { Pane, scrollBox } from '../../ui/Pane'
import { Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Select } from '../../ui/Select'
import { toast } from '../../ui/toast'
import { copyLink } from '../work-kit/ItemMenu'
import { projectList } from '../work-kit/reads'
import { addNewest, DOMAINS, days, dayTitle, domainOf, type Feed, type Line, target } from './events'
import './activity.css'

// The rows of one filter. It keeps the older rows through a reload.
class Log {
  private feed: Feed | undefined

  constructor(
    private readonly kind: string,
    private readonly project: string,
  ) {}

  private read(signal?: AbortSignal, before?: number): Promise<EventPage> {
    const kinds = DOMAINS.find((d) => d.id === this.kind)?.kinds.join(',')
    const query = { newest: 1, limit: 200, kinds, project: this.project || undefined, before }
    return get<EventPage>('/v1/events/rows', signal ? { query, signal } : { query })
  }

  readonly load = async (signal: AbortSignal): Promise<Feed> => {
    this.feed = addNewest(this.feed, await this.read(signal))
    return this.feed
  }

  async older(): Promise<void> {
    const oldest = this.feed?.events.at(-1)?.seq
    if (oldest === undefined) return
    const page = await this.read(undefined, oldest)
    this.feed = { events: [...(this.feed?.events ?? []), ...page.events], more: page.more }
    await resource(this.key, this.load, ['kind/*']).reload()
  }

  get key(): string {
    return `activity:${this.kind}:${this.project}`
  }
}

const logs = new Map<string, Log>()

function logOf(kind: string, project: string): Log {
  const made = new Log(kind, project)
  const log = logs.get(made.key) ?? made
  logs.set(log.key, log)
  return log
}

// New rows at the top must not move the rows that show.
function useKeptScroll(top: number | undefined): void {
  const box = scrollBox()
  const height = box?.scrollHeight ?? 0
  const last = useRef(top)
  useLayoutEffect(() => {
    if (box && last.current !== top && box.scrollTop > 0) box.scrollTop += box.scrollHeight - height
    last.current = top
  }, [top])
}

const time = new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit' })

function EventRow({ line }: { line: Line }) {
  const e = line.event
  const domain = domainOf(e.kind)
  const { to, url } = target(e)
  const text = line.count > 1 ? `${line.count} changes. ${e.summary}` : e.summary || e.kind
  const kind = line.count > 1 ? 'item changes' : e.kind.replace(/[._]/g, ' ')
  const word = kind.charAt(0).toUpperCase() + kind.slice(1)
  return (
    <li class="row">
      <span class="cell s m">
        <time class="fact" dateTime={e.at}>
          {time.format(new Date(e.at))}
        </time>
      </span>
      <span class="lead kind s m" title={word}>
        <Icon name={domain.icon} />
        <span>{word}</span>
      </span>
      <div class="two">
        <div class="title">
          {to ? (
            <Link to={to} class="lk" data-fid={line.id} title={text}>
              {text}
            </Link>
          ) : url ? (
            <a class="lk" href={url} target="_blank" rel="noopener" data-fid={line.id} title={text}>
              {text}
            </a>
          ) : (
            <span class="lk">{text}</span>
          )}
        </div>
      </div>
      <span class="k">{e.item}</span>
      <span class="cell s m">{e.actor}</span>
      <span class="act h">
        {(to || url) && (
          <IconButton
            small
            icon="link"
            label={`Copy the link of: ${text}`}
            onClick={() => void copyLink(url ?? to ?? '')}
          />
        )}
      </span>
    </li>
  )
}

function Days({ feed, older }: { feed: Feed; older(): void }) {
  useKeptScroll(feed.events[0]?.seq)
  const now = new Date()
  return (
    <div class="act-list">
      {days(feed.events).map((d) => (
        <Section key={d.day} title={dayTitle(d.day, now)}>
          <Rows label={dayTitle(d.day, now)} cols="act">
            {d.lines.map((l) => (
              <EventRow key={l.id} line={l} />
            ))}
          </Rows>
        </Section>
      ))}
      {feed.more && (
        <div class="f">
          <Button onClick={older}>Older</Button>
        </div>
      )}
    </div>
  )
}

export function Activity({ query }: RouteProps) {
  const kind = query.get('kind') ?? 'all'
  const project = query.get('project') ?? ''
  const log = logOf(kind, project)
  const feed = useResource(log.key, log.load, ['kind/*'])
  const projects = useResource('project.list', projectList, ['state/feed'])
  const older = () =>
    void log.older().catch((err: Error) => {
      toast({ title: err.message, state: 'fail' })
    })
  return (
    <div class="pg fix">
      <PageHead title="Activity" answer="All that people, agents and vendors did." />
      <div class="tools">
        <Chips
          label="Kind"
          value={[kind]}
          onChange={(next) => {
            const picked = next.find((v) => v !== kind)
            setQuery({ kind: picked === 'all' ? undefined : picked })
          }}
          options={[{ value: 'all', label: 'All' }, ...DOMAINS.map((d) => ({ value: d.id, label: d.label }))]}
        />
        <span class="grow" />
        <Select
          aria-label="Project"
          value={project}
          onChange={(e) => setQuery({ project: e.currentTarget.value || undefined })}
          options={[
            { value: '', label: 'All projects' },
            ...(projects.data.value?.projects ?? []).map((p) => ({ value: p.identifier, label: p.name })),
          ]}
        />
      </div>
      <Pane>
        <Loaded of={feed} empty={(f) => (f.events.length ? undefined : 'No activity.')}>
          {(f) => <Days key={log.key} feed={f} older={older} />}
        </Loaded>
      </Pane>
    </div>
  )
}

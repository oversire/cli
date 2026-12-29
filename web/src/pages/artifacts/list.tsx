import { useEffect, useRef, useState } from 'preact/hooks'
import { get } from '../../api/client'
import { type Resource, useResource } from '../../api/resource'
import { session } from '../../api/session'
import type { ArtifactRow, ArtifactsPage } from '../../api/wire/artifact'
import type { RouteProps } from '../../shell/registry'
import { navigate, setQuery } from '../../shell/router'
import { Button } from '../../ui/Button'
import { Chips } from '../../ui/Chips'
import { Icon } from '../../ui/Icon'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { PageHead } from '../../ui/PageHead'
import { Pane } from '../../ui/Pane'
import { Rows } from '../../ui/Rows'
import { Select } from '../../ui/Select'
import { Status } from '../../ui/Status'
import { toast } from '../../ui/toast'
import { type Panel, RowMenu, RowPanel } from './menu'
import {
  ago,
  answer,
  changedAt,
  copyMark,
  type Filters,
  filtersOf,
  kindOf,
  listRows,
  projectsOf,
  STATE_FILTERS,
  sessionMark,
  viewer,
} from './state'
import './artifacts.css'

// The artifacts of all machines. It also reads again on focus and each minute, for the artifacts of the members.
function useArtifacts(ticket?: string): Resource<ArtifactsPage> {
  const r = useResource(
    `artifacts:${ticket ?? ''}`,
    (signal) => get<ArtifactsPage>('/v1/artifacts', { query: { all: 1, ticket }, signal }),
    ['kind/artifact.*', 'state/artifacts'],
  )
  useEffect(() => {
    const again = () => void r.reload()
    const timer = setInterval(again, 60_000)
    addEventListener('focus', again)
    return () => {
      clearInterval(timer)
      removeEventListener('focus', again)
    }
  }, [r])
  return r
}

function Title({ row }: { row: ArtifactRow }) {
  const to = viewer(row.local, row.machine, session.value?.machine)
  const title = row.title || row.name
  if ('off' in to)
    return (
      <button
        type="button"
        class="lk"
        data-fid={row.id}
        onClick={() => toast({ title: to.off, state: 'warn' })}
      >
        {title}
      </button>
    )
  return (
    <a class="lk" data-fid={row.id} href={to.href}>
      {title}
    </a>
  )
}

type ItemProps = { row: ArtifactRow; reload(): Promise<void>; show(panel: Panel): void }

function Item({ row, reload, show }: ItemProps) {
  const kind = kindOf(row.kind ?? 'html')
  const copy = copyMark(row)
  const link = row.session && sessionMark(row.session)
  return (
    <li class="row tall art-row">
      <div class="two">
        <div class="f">
          <Title row={row} />
        </div>
        <div class="s m art-facts">
          <span class="art-kind">
            <Icon name={kind.icon} />
            {kind.word}
          </span>
          {row.tickets.map((k) => (
            <Link key={k} to={`item/${k}`} class="art-key">
              {k}
            </Link>
          ))}
          <span>{row.machine}</span>
          <span>{ago(changedAt(row), Date.now())}</span>
          <Status state={copy.state}>{copy.text}</Status>
          {link && <Status state={link.state}>{link.text}</Status>}
          {row.comments > 0 && <span>{row.comments === 1 ? '1 comment' : `${row.comments} comments`}</span>}
        </div>
      </div>
      <RowMenu row={row} reload={reload} show={show} />
    </li>
  )
}

type ListProps = { page: ArtifactsPage; rows: ArtifactRow[]; reload(): Promise<void> }

// The rows, with a notice for each machine that did not load.
function ArtifactList({ page, rows, reload }: ListProps) {
  const [shown, setShown] = useState<{ row: ArtifactRow; panel: Panel }>()
  return (
    <>
      {page.machines?.map(
        (m) =>
          m.error && (
            <div key={m.machine} class="note">
              <Status state="warn">{m.machine}</Status>
              <span class="grow">{m.error}</span>
            </div>
          ),
      )}
      {rows.length > 0 && (
        <Rows label="Artifacts">
          {rows.map((row) => (
            <Item
              key={`${row.machine}:${row.id}`}
              row={row}
              reload={reload}
              show={(panel) => setShown({ row, panel })}
            />
          ))}
        </Rows>
      )}
      {shown && <RowPanel {...shown} reload={reload} close={() => setShown(undefined)} />}
    </>
  )
}

// A new project is a new path, so the view mounts again. The select then takes the focus back.
let projectPicked = false

function toProject(project: string): void {
  projectPicked = true
  navigate(`artifacts${project && `/${project}`}${location.search}`, { replace: true })
}

function options(all: string, values: (string | undefined)[]) {
  const unique = [...new Set(values.filter((v) => v !== undefined))].sort()
  return [{ value: '', label: all }, ...unique.map((v) => ({ value: v, label: v }))]
}

function FilterBar({ rows, filters }: { rows: ArtifactRow[]; filters: Filters }) {
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (!projectPicked) return
    projectPicked = false
    ref.current?.querySelector<HTMLElement>('[name=project]')?.focus()
  }, [])
  const kinds = [...new Set(rows.map((r) => r.kind ?? 'html'))].sort()
  return (
    <div ref={ref} class="tools art-filters">
      <Chips
        label="Kind"
        options={kinds.map((k) => ({ value: k, label: kindOf(k).word }))}
        value={filters.kind ? [filters.kind] : []}
        onChange={(v) => setQuery({ kind: v.find((k) => k !== filters.kind) })}
      />
      <Select
        aria-label="State"
        value={filters.state ?? ''}
        options={[{ value: '', label: 'Any state' }, ...STATE_FILTERS]}
        onChange={(e) => setQuery({ state: e.currentTarget.value || undefined })}
      />
      <Select
        name="project"
        aria-label="Project"
        value={filters.project ?? ''}
        options={options('Any project', [filters.project, ...rows.flatMap(projectsOf)])}
        onChange={(e) => toProject(e.currentTarget.value)}
      />
      <Select
        aria-label="Ticket"
        value={filters.ticket ?? ''}
        options={options('Any ticket', [filters.ticket, ...rows.flatMap((r) => r.tickets)])}
        onChange={(e) => setQuery({ ticket: e.currentTarget.value || undefined })}
      />
    </div>
  )
}

function Found({
  page,
  filters,
  reload,
}: {
  page: ArtifactsPage
  filters: Filters
  reload(): Promise<void>
}) {
  const rows = listRows(page.artifacts, filters)
  return (
    <>
      {page.artifacts.length > 0 && <FilterBar rows={page.artifacts} filters={filters} />}
      <Pane>
        {filters.id && (
          <div class="note">
            <span class="grow">The list shows one artifact.</span>
            <Button small onClick={() => setQuery({ id: undefined })}>
              Show all
            </Button>
          </div>
        )}
        <ArtifactList page={page} rows={rows} reload={reload} />
        {page.artifacts.length === 0 && (
          <p class="empty">
            No artifacts yet. An agent makes one with <code>oversire artifact new</code>.
          </p>
        )}
        {page.artifacts.length > 0 && rows.length === 0 && (
          <p class="empty">No artifact matches these filters.</p>
        )}
      </Pane>
    </>
  )
}

export function ArtifactsPageView({ params, query }: RouteProps) {
  const r = useArtifacts()
  const data = r.data.value
  return (
    <div class="pg fix">
      <PageHead title="Artifacts" answer={data && answer(data.artifacts)} />
      <Loaded of={r}>
        {(page) => <Found page={page} filters={filtersOf(params, query)} reload={() => r.reload()} />}
      </Loaded>
    </div>
  )
}

// The Artifacts tab of an item: the same rows for one ticket.
export function ItemArtifacts({ params }: RouteProps) {
  const r = useArtifacts(params.key?.toUpperCase())
  return (
    <Loaded of={r}>
      {(page) => (
        <>
          <ArtifactList page={page} rows={listRows(page.artifacts, {})} reload={() => r.reload()} />
          {page.artifacts.length === 0 && <p class="empty">No artifacts for this item.</p>}
        </>
      )}
    </Loaded>
  )
}

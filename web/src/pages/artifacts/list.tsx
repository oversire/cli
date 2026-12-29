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
import { Select } from '../../ui/Select'
import { Status } from '../../ui/Status'
import { StatusGlyph } from '../../ui/StatusGlyph'
import { type Column, Table } from '../../ui/Table'
import { toast } from '../../ui/toast'
import { age } from '../work-kit/item'
import { type Panel, RowMenu, RowPanel } from './menu'
import {
  ago,
  answer,
  changedAt,
  copyMark,
  copyWord,
  type Filters,
  filtersOf,
  kindOf,
  listRows,
  type Mark,
  openRow,
  projectsOf,
  STATE_FILTERS,
  sessionMark,
  sessionWord,
  sortOf,
  sortParam,
  sortRows,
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
  const to = openRow(row, session.value?.machine)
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
  if ('to' in to)
    return (
      <Link class="lk" data-fid={row.id} to={to.to}>
        {title}
      </Link>
    )
  return (
    <a class="lk" data-fid={row.id} href={to.href}>
      {title}
    </a>
  )
}

// A state with a short word. The tooltip and a screen reader get the full text.
function Short({ mark, word }: { mark: Mark; word: string }) {
  return (
    <span class={`st ${mark.state}`} title={mark.text}>
      <StatusGlyph state={mark.state} />
      <span aria-hidden="true">{word}</span>
      <span class="sr">{mark.text}</span>
    </span>
  )
}

type Show = (row: ArtifactRow, panel: Panel) => void

function columns(reload: () => Promise<void>, show: Show): Column<ArtifactRow>[] {
  const now = new Date()
  return [
    {
      id: 'name',
      label: 'Name',
      look: 'main',
      sortable: true,
      cell: (row) => (
        <div class="name">
          <Title row={row} />
          {row.comments > 0 && <span>{row.comments === 1 ? '1 comment' : `${row.comments} comments`}</span>}
        </div>
      ),
    },
    {
      id: 'type',
      label: 'Type',
      width: 88,
      sortable: true,
      cell: (row) => {
        const kind = kindOf(row.kind ?? 'html')
        return (
          <span class="kind" title={kind.word}>
            <Icon name={kind.icon} />
            {kind.word}
          </span>
        )
      },
    },
    {
      id: 'ticket',
      label: 'Ticket',
      width: 134,
      sortable: true,
      cell: ({ tickets: [first, ...more] }) =>
        first && (
          <>
            <Link to={`item/${first}`} class="k">
              {first}
            </Link>
            {more.length > 0 && <span title={more.join(', ')}> +{more.length}</span>}
          </>
        ),
    },
    { id: 'machine', label: 'Machine', width: 76, sortable: true, cell: (row) => row.machine },
    {
      id: 'changed',
      label: 'Changed',
      width: 78,
      num: true,
      sortable: true,
      cell: (row) => {
        const at = changedAt(row)
        return <span title={ago(at, now.getTime())}>{age(new Date(at).toISOString(), now)}</span>
      },
    },
    {
      id: 'published',
      label: 'Published',
      width: 92,
      sortable: true,
      cell: (row) => <Short mark={copyMark(row)} word={copyWord(row)} />,
    },
    {
      id: 'session',
      label: 'Session',
      width: 92,
      sortable: true,
      cell: (row) =>
        row.session && row.session.state !== 'none' ? (
          <Short mark={sessionMark(row.session)} word={sessionWord(row.session)} />
        ) : null,
    },
    {
      id: 'actions',
      label: 'Actions',
      width: 40,
      look: 'acts',
      cell: (row) => <RowMenu row={row} reload={reload} show={(panel) => show(row, panel)} />,
    },
  ]
}

type ListProps = { page: ArtifactsPage; rows: ArtifactRow[]; sort: string | null; reload(): Promise<void> }

// The table, with a notice for each machine that did not load.
function ArtifactList({ page, rows, sort, reload }: ListProps) {
  const [shown, setShown] = useState<{ row: ArtifactRow; panel: Panel }>()
  const by = sortOf(sort)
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
        <Table
          label="Artifacts"
          columns={columns(reload, (row, panel) => setShown({ row, panel }))}
          rows={sortRows(rows, by)}
          rowKey={(row) => `${row.machine}:${row.id}`}
          sort={by}
          onSort={(next) => setQuery({ sort: sortParam(next) })}
        />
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
  sort,
  reload,
}: {
  page: ArtifactsPage
  filters: Filters
  sort: string | null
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
        <ArtifactList page={page} rows={rows} sort={sort} reload={reload} />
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
        {(page) => (
          <Found
            page={page}
            filters={filtersOf(params, query)}
            sort={query.get('sort')}
            reload={() => r.reload()}
          />
        )}
      </Loaded>
    </div>
  )
}

// The Artifacts tab of an item: the same rows for one ticket.
export function ItemArtifacts({ params, query }: RouteProps) {
  const r = useArtifacts(params.key?.toUpperCase())
  return (
    <Loaded of={r}>
      {(page) => (
        <>
          <ArtifactList
            page={page}
            rows={listRows(page.artifacts, {})}
            sort={query.get('sort')}
            reload={() => r.reload()}
          />
          {page.artifacts.length === 0 && <p class="empty">No artifacts for this item.</p>}
        </>
      )}
    </Loaded>
  )
}

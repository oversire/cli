// The tab "Changes" of an epic: the reviews and the pull requests of the members.
import { get } from '../../api/client'
import { useResource } from '../../api/resource'
import type { PullRow } from '../../api/wire/ci'
import type { ReviewLinks, ReviewsPage } from '../../api/wire/review'
import type { EpicView } from '../../api/wire/work'
import { epicChangesView } from '../../shell/prefs'
import { registry } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { Button, buttonClass } from '../../ui/Button'
import { Checkbox } from '../../ui/Checkbox'
import { keyPx } from '../../ui/columns'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { openMenu } from '../../ui/Menu'
import { Pane } from '../../ui/Pane'
import { Status } from '../../ui/Status'
import type { StatusKind } from '../../ui/StatusGlyph'
import { type Column, Table } from '../../ui/Table'
import { toast } from '../../ui/toast'
import { read } from '../work-kit/reads'
import { withEpic } from './body'
import { type ChangeRow, changeRow, changes, day } from './model'
import { TableTools, useTableView } from './TableTools'
import { tableRows, type ViewSpec } from './tableView'

// The reads of the changes. With no epic they send no request.
export function useChangeReads(view: EpicView | undefined) {
  const keys = view?.members.map((m) => m.key).join(',') ?? ''
  const reviews = useResource(
    `epic-reviews:${keys}`,
    async (signal) =>
      keys
        ? get<ReviewsPage>('/v1/reviews', { query: { all: 1, merged: 1, keys }, signal })
        : { reviews: [], notPushed: [] },
    ['state/reviews', 'state/group'],
  )
  const pulls = useResource(
    keys ? 'epic-pulls' : 'epic-pulls:none',
    async (signal) => (keys ? read<{ prs: PullRow[] }>('pr.list', { limit: 200 }, signal) : { prs: [] }),
    ['state/feed'],
  )
  return { reviews, pulls }
}

// The short word of a state, its glyph and the full text.
const STATES: Record<string, [word: string, glyph: StatusKind, full: string]> = {
  ready: ['Ready', 'you', 'Ready for review'],
  waiting: ['Working', 'wait', 'The agent works'],
  conflict: ['Conflict', 'fail', 'Merge conflict'],
  approved: ['Approved', 'queue', 'Approved'],
  open: ['Open', 'plan', 'Pull request'],
  closed: ['Closed', 'stop', 'Pull request'],
  merged: ['Merged', 'pass', 'Merged'],
}

const clock = (iso: string) =>
  new Date(iso).toLocaleTimeString('en-GB', { hour: '2-digit', minute: '2-digit' })

// A change that is not merged counts as the newest.
const mergedOf = (r: ChangeRow) =>
  r.mergedAt ? Date.parse(r.mergedAt) : r.merged ? undefined : Number.MAX_SAFE_INTEGER

const CHANGES: ViewSpec<ChangeRow> = {
  orders: [
    { id: 'merged', label: 'Date merged', down: true, value: mergedOf },
    { id: 'key', label: 'Number', value: (r) => r.key },
    { id: 'title', label: 'Title', value: (r) => r.title },
    { id: 'state', label: 'State', value: (r) => Object.keys(STATES).indexOf(r.state) },
    { id: 'repo', label: 'Repository', value: (r) => r.repos.join(', ') },
    { id: 'commits', label: 'Commits', down: true, value: (r) => r.commits },
    {
      id: 'lines',
      label: 'Changed lines',
      down: true,
      value: (r) => (r.added === undefined ? undefined : r.added + (r.removed ?? 0)),
    },
  ],
  first: { by: 'merged', down: true },
  states: Object.entries(STATES).map(([state, [word]]) => [state, word]),
  stateOf: (r) => r.state,
  partsOf: (r) => r.repos,
  words: (r) => [r.key, r.title],
  tie: (a, b) => (mergedOf(b) ?? 0) - (mergedOf(a) ?? 0),
}

function stateText(r: ChangeRow): string {
  const full = STATES[r.review?.state ?? r.state]?.[2]
  const pulls = r.pulls.map((p) => `${p.repo}#${p.number} ${p.state.toLowerCase()}`)
  return [full, ...(r.approved ? ['approved'] : []), ...pulls].join(' · ')
}

// One menu line for each repository. The links are read on use.
async function openArbor(anchor: HTMLElement, key: string): Promise<void> {
  try {
    const links = await get<ReviewLinks>(`/v1/reviews/${encodeURIComponent(key)}/links`)
    if (links.refusal || !links.landed.length) {
      toast({ title: links.refusal || `${key} has no change in Arbor.`, state: 'fail' })
      return
    }
    openMenu(
      anchor,
      links.landed.map((l) => ({
        label: `Open ${l.repo} in Arbor`,
        run: () => void window.open(l.url, '_blank', 'noopener,noreferrer'),
      })),
    )
  } catch (err) {
    toast({ title: err instanceof Error ? err.message : String(err), state: 'fail' })
  }
}

const n = (value: number) => value.toLocaleString('en-US')

function changeColumns(rows: ChangeRow[]): Column<ChangeRow>[] {
  const review = registry().has('work/review')
  const pulls = Math.max(0, ...rows.map((r) => r.pulls.length))
  return [
    {
      id: 'key',
      label: 'Item',
      width: keyPx(rows.map((r) => r.key)),
      sortable: true,
      cell: (r) => (
        <Link class="k" to={`item/${r.key}`}>
          {r.key}
        </Link>
      ),
    },
    {
      id: 'title',
      label: 'Title',
      sortable: true,
      look: 'main',
      cell: (r) => (
        <span class="name">
          <Link
            class="lk"
            data-fid={r.key}
            to={r.review && review ? `work/review/${r.key}` : `item/${r.key}`}
            title={r.title}
          >
            {r.title}
          </Link>
        </span>
      ),
    },
    {
      id: 'state',
      label: 'State',
      width: 88,
      sortable: true,
      cell: (r) => (
        <span title={stateText(r)}>
          <Status state={STATES[r.state]?.[1] ?? 'idle'}>{STATES[r.state]?.[0] ?? r.state}</Status>
        </span>
      ),
    },
    {
      id: 'repo',
      label: 'Repository',
      width: 92,
      sortable: true,
      cell: (r) => <span title={r.repos.join(', ')}>{r.repos.join(', ')}</span>,
    },
    { id: 'commits', label: 'Commits', width: 72, num: true, sortable: true, cell: (r) => r.commits },
    {
      id: 'lines',
      label: 'Lines',
      width: 118,
      num: true,
      sortable: true,
      cell: (r) =>
        r.added !== undefined && (
          <>
            <span class="add">+{n(r.added)}</span> <span class="del">−{n(r.removed ?? 0)}</span>
          </>
        ),
    },
    {
      id: 'merged',
      label: 'Merged',
      width: 98,
      num: true,
      sortable: true,
      cell: (r) => r.mergedAt && `${day(r.mergedAt)}, ${clock(r.mergedAt)}`,
    },
    {
      id: 'arbor',
      label: 'Arbor',
      width: 64 + 48 * pulls,
      look: 'acts',
      cell: (r) => (
        <>
          {r.review?.landed?.some((l) => l.from && l.to) && (
            <Button small onClick={(e) => void openArbor(e.currentTarget, r.key)}>
              Arbor
            </Button>
          )}
          {r.pulls.map((p) => (
            <a
              key={p.url}
              class={buttonClass('default', true)}
              href={p.url}
              target="_blank"
              rel="noopener noreferrer"
            >
              #{p.number}
            </a>
          ))}
        </>
      ),
    },
  ]
}

export const Changes = withEpic(function ChangesBody({ view, query }) {
  const { reviews, pulls } = useChangeReads(view)
  const table = useTableView({ epic: view.id, spec: CHANGES, saved: epicChangesView, query })
  const approved = query.get('approved') === '1'
  // With no tracker pull requests, the reviews still show.
  const list = (all: boolean) =>
    changes(view.members, reviews.data.value?.reviews ?? [], pulls.data.value?.prs ?? [], all)
  const all = list(true)
  const rows = (approved ? all : list(false)).map(changeRow)
  const shown = tableRows(rows, CHANGES, table.view)
  return (
    <>
      <TableTools
        word="changes"
        partWord="Repository"
        rows={rows}
        shown={shown.length}
        spec={CHANGES}
        {...table}
      >
        {all.some((c) => c.approved && !c.merged) && (
          <Checkbox
            label="Show approved"
            checked={approved}
            onChange={(on) => setQuery({ approved: on ? '1' : undefined })}
          />
        )}
      </TableTools>
      <Pane>
        <Loaded of={reviews}>
          {() =>
            shown.length ? (
              <Table
                class="t-changes"
                label="Changes"
                columns={changeColumns(rows)}
                rows={shown}
                rowKey={(r) => r.key}
                sort={table.view.sort}
                onSort={(sort) => table.set({ sort })}
              />
            ) : (
              <p class="empty">{rows.length ? 'No change has this filter.' : 'No changes to show.'}</p>
            )
          }
        </Loaded>
      </Pane>
    </>
  )
})

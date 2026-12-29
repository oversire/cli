// The tabs "Steps" and "Items" of an epic.

import { useState } from 'preact/hooks'
import { useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { EpicView, ItemRow } from '../../api/wire/work'
import { epicItemsView } from '../../shell/prefs'
import { Button } from '../../ui/Button'
import { Checkbox } from '../../ui/Checkbox'
import { keyPx } from '../../ui/columns'
import { Dialog } from '../../ui/Dialog'
import { Field } from '../../ui/Field'
import { IconButton } from '../../ui/IconButton'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Menu } from '../../ui/Menu'
import { Pane } from '../../ui/Pane'
import { Row, Rows } from '../../ui/Rows'
import { Status } from '../../ui/Status'
import type { StatusKind } from '../../ui/StatusGlyph'
import { type Column, Table } from '../../ui/Table'
import { Tag } from '../../ui/Tag'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { io, itemMenu } from '../work-kit/ItemMenu'
import { age, filterRows } from '../work-kit/item'
import { itemList } from '../work-kit/reads'
import { write } from '../work-kit/state'
import { UnsentMark } from '../work-kit/UnsentBoxes'
import { type Body, withEpic } from './body'
import { day, type MemberRow, memberGlyph, memberRow } from './model'
import { TableTools, useTableView } from './TableTools'
import { tableRows, type ViewSpec } from './tableView'

export const Steps = withEpic(function StepsBody({ view }) {
  if (!view.steps.length) return <p class="empty">No steps.</p>
  const status = new Map(view.members.map((m) => [m.key, m.status]))
  return (
    <Rows label="Steps" cols="member">
      {view.steps.map((s) => {
        const waits = s.waitsOnStep ? `step ${s.waitsOnStep}` : s.waitsOnKey
        return (
          <Row
            key={s.key}
            id={s.key}
            to={`item/${s.key}`}
            title={`${s.number}. ${s.title}`}
            k={s.key}
            state={memberGlyph(s.state)}
            sub={waits && `Waits on ${waits}`}
            end={s.critical && <Tag>Critical path</Tag>}
            actions={null}
            cells={[<span class="fact">{status.get(s.key)}</span>]}
          />
        )
      })}
    </Rows>
  )
})

const useItems = (project: string, group: string) =>
  useResource(
    `epic-items:${project}:${group}`,
    (signal) => itemList({ project, limit: 200, group }, signal),
    ['state/feed'],
  )

// The open items of the project that are not in the epic.
function AddDialog({ view, reload, close }: Pick<Body, 'view' | 'reload'> & { close(): void }) {
  const items = useItems(view.project, 'todo,progress,review,blocked')
  const [text, setText] = useState('')
  const [picked, setPicked] = useState<string[]>([])
  const add = async () => {
    const r = await write(io, 'epic.addItems', { project: view.project, epic: view.id, keys: picked })
    if (!r) return
    toast({ title: r.summary })
    reload()
    close()
  }
  const free = (rows: ItemRow[]) =>
    filterRows(rows, { text }).filter((i) => !view.members.some((m) => m.key === i.key))
  return (
    <Dialog title="Add items" width={640} onClose={close}>
      <Field label="Find" hint="A key, a title or a label.">
        <TextInput value={text} onInput={(e) => setText(e.currentTarget.value)} />
      </Field>
      <div class="epic-pick">
        <Loaded of={items}>
          {(list) => (
            <>
              {free(list.items).map((i) => (
                <Checkbox
                  key={i.key}
                  label={`${i.key} ${i.title}${i.epic ? ' (in an epic)' : ''}`}
                  checked={picked.includes(i.key)}
                  onChange={(on) => setPicked(on ? [...picked, i.key] : picked.filter((k) => k !== i.key))}
                />
              ))}
              {list.total > list.items.length && <p class="s m">The list shows {list.items.length} items.</p>}
            </>
          )}
        </Loaded>
      </div>
      <div class="f end">
        <Button kind="ghost" onClick={close}>
          Cancel
        </Button>
        <Button kind="main" disabled={!picked.length} onClick={() => void add()}>
          Add {picked.length || ''}
        </Button>
      </div>
    </Dialog>
  )
}

async function takeOut(view: EpicView, key: string, reload: () => void): Promise<void> {
  const keys = [key]
  if (!(await write(io, 'epic.removeItems', { project: view.project, keys }))) return
  reload()
  const undo = async () => {
    if (await write(io, 'epic.addItems', { project: view.project, epic: view.id, keys })) reload()
  }
  toast({ title: `${key} is not in the epic`, actions: [{ label: 'Undo', run: () => void undo() }] })
}

// The members with the facts of their menu, their links and their done date.
const useMemberRows = (view: EpicView) =>
  useResource(
    `epic-members:${view.project}:${view.id}`,
    (signal) => itemList({ project: view.project, epic: view.id, limit: 1000 }, signal),
    ['state/feed', 'state/store'],
  )

// The state groups in the order of "open first".
const GROUPS: [group: string, label: string, glyph: StatusKind][] = [
  ['progress', 'In progress', 'run'],
  ['review', 'Needs review', 'wait'],
  ['blocked', 'Blocked', 'warn'],
  ['todo', 'To do', 'idle'],
  ['backlog', 'Backlog', 'idle'],
  ['done', 'Done', 'pass'],
  ['canceled', 'Canceled', 'stop'],
]

const time = (iso: string | undefined) => (iso ? Date.parse(iso) : undefined)

const ITEMS: ViewSpec<MemberRow> = {
  orders: [
    { id: 'open', label: 'State: open first', value: (r) => GROUPS.findIndex(([g]) => g === r.group) },
    { id: 'key', label: 'Number', value: (r) => r.key },
    { id: 'title', label: 'Title', value: (r) => r.title },
    { id: 'part', label: 'Parent item', value: (r) => r.item?.parent },
    { id: 'waits', label: 'Most links', down: true, value: (r) => r.links || undefined },
    { id: 'done', label: 'Date done', down: true, value: (r) => time(r.item?.doneAt) },
    { id: 'changed', label: 'Last change', down: true, value: (r) => time(r.item?.updatedAt) },
  ],
  first: { by: 'open', down: false },
  states: GROUPS.map(([group, label]) => [group, label]),
  stateOf: (r) => r.group,
  partsOf: (r) => (r.item?.parent ? [r.item.parent] : []),
  words: (r) => [r.key, r.title],
  tie: (a, b) => (time(b.item?.updatedAt) ?? 0) - (time(a.item?.updatedAt) ?? 0),
}

const glyph = (r: MemberRow): StatusKind =>
  r.state === 'input' || r.state === 'working'
    ? memberGlyph(r.state)
    : (GROUPS.find(([g]) => g === r.group)?.[2] ?? 'idle')

function links(r: MemberRow) {
  if (!r.links) return null
  const done = r.group === 'done'
  const text = [
    r.item?.blockedBy && `${done ? 'Waited for' : 'Waits for'} ${r.item.blockedBy.join(', ')}.`,
    r.item?.blocks && `${done ? 'Unblocked' : 'Unblocks'} ${r.item.blocks.join(', ')}.`,
  ]
    .filter(Boolean)
    .join(' ')
  return (
    <span title={text}>
      <span aria-hidden="true">{r.links}</span>
      <span class="sr">{text}</span>
    </span>
  )
}

const keyLink = (key: string | undefined) =>
  key && (
    <Link class="k" to={`item/${key}`}>
      {key}
    </Link>
  )

function itemColumns(view: EpicView, width: number, reload: () => void): Column<MemberRow>[] {
  const now = new Date()
  const menu = (key: string, item: ItemRow) => [
    ...itemMenu(item, reload),
    ...(canWrite.value
      ? ['separator' as const, { label: 'Take out of the epic', run: () => void takeOut(view, key, reload) }]
      : []),
  ]
  return [
    { id: 'key', label: 'Item', width, sortable: true, cell: (r) => keyLink(r.key) },
    {
      id: 'title',
      label: 'Title',
      sortable: true,
      look: 'main',
      cell: (r) => (
        <span class="name">
          <Link class="lk" data-fid={r.key} to={`item/${r.key}`} title={r.title}>
            {r.title}
          </Link>
          {!!r.item?.unsent?.count && <UnsentMark tracker={r.item.unsent.tracker} />}
        </span>
      ),
    },
    {
      id: 'open',
      label: 'State',
      width: 104,
      sortable: true,
      cell: (r) => <Status state={glyph(r)}>{r.item?.status ?? r.status}</Status>,
    },
    { id: 'part', label: 'Part of', width, sortable: true, cell: (r) => keyLink(r.item?.parent) },
    { id: 'waits', label: 'Links', width: 58, num: true, sortable: true, cell: links },
    {
      id: 'done',
      label: 'Done',
      width: 74,
      num: true,
      sortable: true,
      cell: (r) => r.item?.doneAt && day(r.item.doneAt),
    },
    {
      id: 'changed',
      label: 'Changed',
      width: 78,
      num: true,
      sortable: true,
      cell: (r) => r.item && age(r.item.updatedAt, now),
    },
    {
      id: 'menu',
      label: 'Menu',
      width: 40,
      look: 'acts',
      cell: (r) =>
        r.item && (
          <Menu
            trigger={<IconButton small icon="more" label={`Actions of ${r.key}`} />}
            items={menu(r.key, r.item)}
          />
        ),
    },
  ]
}

export const Items = withEpic(function ItemsBody({ view, query, reload }) {
  const [adding, setAdding] = useState(false)
  const items = useMemberRows(view)
  const known = new Map(items.data.value?.items.map((i) => [i.key, i]))
  const rows = view.members.map((m) => memberRow(m, known.get(m.key)))
  const table = useTableView({ epic: view.id, spec: ITEMS, saved: epicItemsView, query })
  const shown = tableRows(rows, ITEMS, table.view)
  const width = keyPx(rows.flatMap((r) => [r.key, r.item?.parent ?? '']))
  const changed = () => {
    reload()
    void items.reload()
  }
  return (
    <>
      <TableTools word="items" partWord="Parent" rows={rows} shown={shown.length} spec={ITEMS} {...table}>
        {canWrite.value && <Button onClick={() => setAdding(true)}>Add items</Button>}
      </TableTools>
      <Pane>
        <Loaded of={items}>
          {(list) => (
            <>
              {list.cut && <p class="s m">{list.cut}</p>}
              {shown.length ? (
                <Table
                  class="t-items"
                  label="Items"
                  columns={itemColumns(view, width, changed)}
                  rows={shown}
                  rowKey={(r) => r.key}
                  sort={table.view.sort}
                  onSort={(sort) => table.set({ sort })}
                />
              ) : (
                <p class="empty">{rows.length ? 'No item has this filter.' : 'This epic has no items.'}</p>
              )}
            </>
          )}
        </Loaded>
      </Pane>
      {adding && <AddDialog view={view} reload={changed} close={() => setAdding(false)} />}
    </>
  )
})

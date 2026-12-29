// The head of the item page: the title, the facts of its place, the main button and the parent rules.
import { useState } from 'preact/hooks'
import { canWrite } from '../../api/session'
import type { EpicRow, ItemView } from '../../api/wire/work'
import { registry } from '../../shell/registry'
import { href, navigate } from '../../shell/router'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { Dialog } from '../../ui/Dialog'
import { Field } from '../../ui/Field'
import { IconButton } from '../../ui/IconButton'
import { Link } from '../../ui/Link'
import { LinkButton } from '../../ui/LinkButton'
import { Menu, type MenuItem, openMenu } from '../../ui/Menu'
import { PageHead } from '../../ui/PageHead'
import { useKeptFocus } from '../../ui/roving'
import { Status } from '../../ui/Status'
import { Tag } from '../../ui/Tag'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { copy, io, itemMenu } from '../work-kit/ItemMenu'
import { read } from '../work-kit/reads'
import { StateMenu } from '../work-kit/StateMenu'
import { write } from '../work-kit/state'
import { FieldMark, UnsentBoxes } from '../work-kit/UnsentBoxes'
import { canChange, run, useNeeds, useReview, useRuns, useSessions, writable } from './data'
import { deletedText, type MainButton, mainButton, openSubs, parentRule, planWaits, stepper } from './model'

type Props = { item: ItemView; changed(): void }

function useMain(item: ItemView): MainButton | undefined {
  const needs = useNeeds().data.value
  const sessions = useSessions().data.value
  const plan = useReview(item.key, 'plan').data.value
  return mainButton(item, {
    needs: needs?.rows.filter((r) => r.key === item.key) ?? [],
    sessions: sessions?.sessions.filter((s) => s.key === item.key) ?? [],
    planPending: !!plan && planWaits(plan.summary),
    sessionTab: registry().has('item/session'),
  })
}

function Main({ item, changed }: Props) {
  const main = useMain(item)
  if (!main) return null
  if ('to' in main)
    return (
      <LinkButton kind="main" to={main.to} data-fid="main">
        {main.label}
      </LinkButton>
    )
  if (!canWrite.value) return null
  return (
    <Button kind="main" data-fid="main" onClick={() => void run(main.action, main.args, changed)}>
      {main.label}
    </Button>
  )
}

async function archive(key: string, changed: () => void): Promise<void> {
  if (!(await write(io, 'item.archive', { key }))) return
  const undo = () => void run('item.archive', { key, on: false }, changed)
  toast({ title: `${key} is archived`, actions: [{ label: 'Undo', run: undo }] })
  changed()
}

async function remove(key: string, changed: () => void): Promise<void> {
  const body = 'The ticket goes out of all lists. You can restore it for 30 days.'
  if (!(await ask({ title: `Delete ${key}?`, body, yes: 'Delete', risk: true }))) return
  if (!(await write(io, 'item.delete', { key }))) return
  const undo = () => void run('item.restore', { key }, changed)
  toast({ title: `${key} is deleted`, actions: [{ label: 'Undo', run: undo }] })
  changed()
}

function moreItems(item: ItemView, changed: () => void, hasRun: boolean, rename: () => void): MenuItem[] {
  const { key } = item
  const base = itemMenu(item, changed).filter(
    (m) => m === 'separator' || (m.label !== 'Open' && !(hasRun && m.label === 'Start a run')),
  )
  const own: MenuItem[] = hasRun
    ? [{ label: 'Open the run', run: () => navigate(`item/${key}/runbook`) }]
    : []
  if (canWrite.value) {
    own.push(
      ...(openSubs(item.subItems)
        ? [{ label: 'Run all sub-items…', run: () => navigate(`run/conduct/new?key=${key}`) }]
        : []),
      { label: 'Rename', run: rename },
      { label: 'Enhance', run: () => navigate(`intake/enhance/${key}`) },
      ...(item.unread
        ? [{ label: 'Mark as read', run: () => void run('item.markRead', { key }, changed) }]
        : []),
    )
  }
  const markdown = `[${key} ${item.title}](${location.origin + href(`item/${key}`)})`
  const hide: MenuItem[] = canChange(item, 'itemRemove')
    ? [
        'separator',
        { label: 'Archive', run: () => void archive(key, changed) },
        { label: 'Delete', risk: true, run: () => void remove(key, changed) },
      ]
    : []
  return [
    ...own,
    ...base,
    { label: 'Copy Markdown link', icon: 'copy', run: () => void copy(markdown) },
    ...hide,
  ]
}

function Rename({ item, changed, onClose }: Props & { onClose(): void }) {
  const [title, setTitle] = useState(item.title)
  return (
    <Dialog title={`Rename ${item.key}`} onClose={onClose}>
      <form
        class="it-form"
        onSubmit={async (e) => {
          e.preventDefault()
          if (!title.trim()) return
          if (await run('item.edit', { key: item.key, title: title.trim() }, changed)) onClose()
        }}
      >
        <Field label="Title">
          <TextInput value={title} required onInput={(e) => setTitle(e.currentTarget.value)} />
        </Field>
        <div class="f end">
          <Button kind="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" kind="main" disabled={!title.trim()}>
            Save
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

async function pickEpic(anchor: HTMLElement, item: ItemView, changed: () => void): Promise<void> {
  const { key, project } = item
  try {
    const epics = await read<EpicRow[]>('epic.list', { project })
    openMenu(anchor, [
      ...epics.map((e) => ({
        label: e.title,
        disabled: e.id === item.epicInfo?.id,
        run: () => void run('epic.addItems', { epic: e.id, keys: [key], project }, changed),
      })),
      'separator' as const,
      {
        label: 'No epic',
        disabled: !item.epicInfo,
        run: () => void run('epic.removeItems', { project, keys: [key] }, changed),
      },
    ])
  } catch (err) {
    toast({ title: err instanceof Error ? err.message : String(err), state: 'fail' })
  }
}

function Place({ item, changed }: Props) {
  const epic = item.epicInfo
  const place = stepper(item.key, item.siblings)
  const open = openSubs(item.subItems)
  return (
    <span class="it-place">
      {writable(item) ? <StateMenu item={item} changed={changed} /> : <Tag>{item.status ?? 'No state'}</Tag>}
      <FieldMark unsent={item.unsent} field="status" class="open-narrow" />
      {open > 0 && <span class="s">{open} sub-items open</span>}
      {item.priority && item.priority.toLowerCase() !== 'none' && <Tag>{item.priority}</Tag>}
      {epic && (
        <Link to={`epic/${item.project}/${encodeURIComponent(epic.id)}`} class="it-epic">
          {epic.title}
        </Link>
      )}
      {writable(item) && (
        <Button
          small
          kind="ghost"
          aria-haspopup="menu"
          onClick={(e) => void pickEpic(e.currentTarget, item, changed)}
        >
          Move to epic
        </Button>
      )}
      {place && item.parent && (
        <span class="f">
          <span class="s">
            Sub-item {place.n} of {place.of} in <Link to={`item/${item.parent}`}>{item.parent}</Link>
          </span>
          {place.prev && (
            <LinkButton small kind="ghost" to={`item/${place.prev}`} data-fid="prev">
              Previous
            </LinkButton>
          )}
          {place.next && (
            <LinkButton small kind="ghost" to={`item/${place.next}`} data-fid="next">
              Next
            </LinkButton>
          )}
        </span>
      )}
    </span>
  )
}

async function closeSubItems(item: ItemView, changed: () => void): Promise<void> {
  const keys = item.subItems.filter((s) => !s.done).map((s) => s.key)
  const yes = await ask({ title: 'Close sub-items', body: `Close ${keys.join(', ')}?`, yes: 'Close them' })
  if (yes) await run('item.closeSubItems', { key: item.key }, changed)
}

function ParentRules({ item, changed }: Props) {
  const rule = parentRule(item)
  const { key } = item
  if (rule === 'doneWithOpen')
    return (
      <div class="note">
        <Status state="warn">
          The tracker says {item.status ?? 'Done'}, but {openSubs(item.subItems)} sub-items are open.
        </Status>
        <span class="grow" />
        {canWrite.value && (
          <>
            <Button small onClick={() => void run('item.reopen', { key }, changed)}>
              Reopen parent
            </Button>
            <Button small onClick={() => void closeSubItems(item, changed)}>
              Close sub-items
            </Button>
          </>
        )}
      </div>
    )
  if (rule === 'canClose')
    return (
      <div class="note">
        <Status state="you">Close the parent?</Status>
        <span class="grow s">All {item.subItems.length} sub-items ended.</span>
        {canWrite.value && (
          <Button small onClick={() => void run('item.setStatus', { key, status: 'done' }, changed)}>
            Close {key}
          </Button>
        )}
      </div>
    )
  return null
}

function Deleted({ item, changed }: Props) {
  // The focus goes to the title when Restore takes the note away.
  const kept = useKeptFocus<HTMLDivElement>('button')
  return (
    <div class="note" {...kept}>
      <div class="grow">
        <b>This ticket is deleted</b>
        <div class="s m">{item.deleted && deletedText(item.deleted, new Date())}</div>
      </div>
      {canWrite.value && (
        <Button small kind="main" onClick={() => void run('item.restore', { key: item.key }, changed)}>
          Restore
        </Button>
      )}
    </div>
  )
}

const crumbOf = (key: string, project: string) => [
  { to: 'work', label: 'Work' },
  { to: `project/${project}`, label: project },
  { to: `item/${key}`, label: key },
]

// The head draws from the first paint, so the h1 stays the same element while the item loads.
export function Head({ itemKey, item, changed }: { itemKey: string; item?: ItemView; changed(): void }) {
  const [renaming, setRenaming] = useState(false)
  const hasRun = !!useRuns(itemKey).data.value?.length
  const link = location.origin + href(`item/${itemKey}`)
  return (
    <>
      <PageHead
        title={item?.title ?? itemKey}
        name={item ? `${itemKey} ${item.title}` : itemKey}
        mark={item && <FieldMark unsent={item.unsent} field="title" />}
        crumb={crumbOf(itemKey, item?.project ?? itemKey.replace(/-\d+$/, ''))}
        answer={item && <Place item={item} changed={changed} />}
        actions={
          item &&
          !item.deleted && (
            <>
              <Main item={item} changed={changed} />
              <IconButton icon="link" label="Copy the link" onClick={() => void copy(link)} />
              <Menu
                trigger={<IconButton icon="more" label="More" data-fid="more" />}
                items={moreItems(item, changed, hasRun, () => setRenaming(true))}
              />
            </>
          )
        }
      />
      {item?.deleted && <Deleted item={item} changed={changed} />}
      {item && (
        <UnsentBoxes
          unsent={item.unsent}
          of={{ key: item.key }}
          {...(writable(item) ? { act: (id, args) => run(id, args, changed) } : {})}
        />
      )}
      {item && !item.deleted && <ParentRules item={item} changed={changed} />}
      {item?.notes?.map((n) => (
        <div key={n} class="note">
          <Status state="warn">{n}</Status>
        </div>
      ))}
      {item && renaming && <Rename item={item} changed={changed} onClose={() => setRenaming(false)} />}
    </>
  )
}

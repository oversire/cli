import { canWrite, inOversire } from '../../api/session'
import type { ItemRow } from '../../api/wire/work'
import { href, navigate } from '../../shell/router'
import { ask } from '../../ui/ask'
import { IconButton } from '../../ui/IconButton'
import { Menu, type MenuItem, openMenu } from '../../ui/Menu'
import { toast } from '../../ui/toast'
import { act, statuses } from './reads'
import { moveItem, type WriteIO, write } from './state'

export const io: WriteIO = { act, ask, toast }

export type ItemFacts = Pick<ItemRow, 'key' | 'project' | 'url' | 'favorite' | 'status' | 'statusId'>

// A page on plain HTTP has no navigator.clipboard.
export async function copy(text: string): Promise<void> {
  if (navigator.clipboard) {
    await navigator.clipboard.writeText(text)
  } else {
    const area = document.createElement('textarea')
    area.value = text
    document.body.append(area)
    area.select()
    const done = document.execCommand('copy')
    area.remove()
    if (!done) throw new Error('The browser did not copy the text.')
  }
  toast({ title: 'Copied', body: text })
}

// Copies the address of a page of the app, or the address of a vendor.
export const copyLink = (to: string) => copy(/^https?:/.test(to) ? to : location.origin + href(to))

async function run(id: string, args: object, changed: () => void): Promise<void> {
  const r = await write(io, id, args)
  if (!r) return
  toast({ title: r.summary })
  changed()
}

// The states of the project of an item, as a menu at the anchor.
export async function openStates(anchor: HTMLElement, item: ItemFacts, changed: () => void): Promise<void> {
  try {
    const from = { id: item.statusId ?? '', name: item.status ?? '' }
    const list = await statuses(item.project)
    openMenu(
      anchor,
      list.map((s) => ({
        label: s.name,
        disabled: s.id === item.statusId,
        run: () => void moveItem(io, item.key, from, s, changed),
      })),
    )
  } catch (err) {
    toast({ title: err instanceof Error ? err.message : String(err), state: 'fail' })
  }
}

function writes(item: ItemFacts, changed: () => void): MenuItem[] {
  const { key, favorite } = item
  return [
    {
      label: favorite ? 'Remove from Favorites' : 'Add to Favorites',
      icon: 'star',
      run: () => void run('item.favorite', { key, on: !favorite }, changed),
    },
    { label: 'Add to the queue', run: () => void run('queue.add', { key }, changed) },
    { label: 'Start', run: () => void run('session.start', { key }, changed) },
    { label: 'Start a run', run: () => void run('runbook.start', { key }, changed) },
    {
      label: 'Move to a state',
      // The focus is on the trigger again when the menu closes.
      run: () => void openStates(document.activeElement as HTMLElement, item, changed),
    },
    'separator',
  ]
}

export function itemMenu(item: ItemFacts, changed: () => void): MenuItem[] {
  const path = `item/${item.key}`
  return [
    { label: 'Open', run: () => navigate(path) },
    ...(canWrite.value ? writes(item, changed) : []),
    { label: 'Copy link', icon: 'link', run: () => void copyLink(path) },
    { label: 'Copy key', icon: 'copy', run: () => void copy(item.key) },
    ...(inOversire(item.url)
      ? []
      : [{ label: 'Open in the tracker', run: () => void window.open(item.url, '_blank', 'noopener') }]),
  ]
}

export function ItemMenu({ item, changed }: { item: ItemFacts; changed(): void }) {
  return (
    <Menu
      trigger={<IconButton small icon="more" label={`Actions of ${item.key}`} />}
      items={itemMenu(item, changed)}
    />
  )
}

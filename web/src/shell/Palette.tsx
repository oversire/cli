import { signal } from '@preact/signals'
import { useEffect, useRef, useState } from 'preact/hooks'
import { Dialog } from '../ui/Dialog'
import { Icon, type IconName } from '../ui/Icon'
import { formatKeys, isMac, rank } from './keys'
import { type Command, type NavEntry, pageCommands, registry } from './registry'
import { navigate } from './router'

export const paletteOpen = signal(false)

const MAX = 50

type Item = {
  id: string
  title: string
  group: string
  icon?: IconName | undefined
  key?: string | undefined
  keys?: string | undefined
  run(): void
}

function fromCommand(group: string, c: Command): Item {
  return { id: `cmd:${c.id}`, title: c.title, group, icon: c.icon, keys: c.keys, run: () => c.run() }
}

function fromNav(e: NavEntry): Item {
  return { id: `page:${e.id}`, title: e.label, group: 'Page', icon: e.icon, run: () => navigate(e.to) }
}

// The commands of the page that shows, all other commands, the pages, then what the areas found.
function matches(query: string, found: Item[]): Item[] {
  const page = pageCommands.value
  const groups = [
    page.map((c) => fromCommand('This page', c)),
    registry()
      .commands.filter((c) => c.id !== 'shell.search' && !page.some((p) => p.id === c.id))
      .map((c) => fromCommand('Command', c)),
    registry().nav.value.map(fromNav),
    query.trim() ? found : [],
  ]
  return groups.flatMap((g) => rank(query, g, (i) => (i.key ? `${i.title} ${i.key}` : i.title))).slice(0, MAX)
}

// The items of the sources of the areas. A source that fails gives no item.
function useSources(): Item[] {
  const [found, setFound] = useState<Item[]>([])
  useEffect(() => {
    const abort = new AbortController()
    for (const source of registry().sources) {
      source.items(abort.signal).then(
        (items) => {
          const add = items.map((i) => ({
            ...i,
            id: `${source.group}:${i.id}`,
            group: source.group,
            run: () => navigate(i.to),
          }))
          if (!abort.signal.aborted) setFound((f) => [...f, ...add])
        },
        () => {},
      )
    }
    return () => abort.abort()
  }, [])
  return found
}

function Search() {
  const [query, setQuery] = useState('')
  const [index, setIndex] = useState(0)
  const list = useRef<HTMLDivElement>(null)
  const items = matches(query, useSources())
  const at = Math.max(0, Math.min(index, items.length - 1))
  const close = () => {
    paletteOpen.value = false
  }
  const run = (item: Item | undefined) => {
    if (!item) return
    close()
    // After the dialog closes and gives the focus back.
    setTimeout(() => item.run())
  }
  const move = (by: number) => setIndex((at + by + items.length) % Math.max(1, items.length))
  useEffect(() => {
    list.current?.querySelector(`#pl-${at}`)?.scrollIntoView({ block: 'nearest' })
  }, [at])
  return (
    <Dialog title="Search or run a command" class="palette" width={600} onClose={close}>
      <div class="ask">
        <Icon name="search" />
        <input
          type="text"
          role="combobox"
          aria-label="Search or run a command"
          aria-expanded="true"
          aria-controls="pl"
          aria-activedescendant={items.length ? `pl-${at}` : undefined}
          placeholder="Search or run a command"
          autoComplete="off"
          autoFocus
          value={query}
          onInput={(e) => {
            setQuery(e.currentTarget.value)
            setIndex(0)
          }}
          onKeyDown={(e) => {
            if (e.key === 'ArrowDown') move(1)
            else if (e.key === 'ArrowUp') move(-1)
            else if (e.key === 'Enter') run(items[at])
            else return
            e.preventDefault()
          }}
        />
        <kbd>Esc</kbd>
      </div>
      <div ref={list} class="list" id="pl" role="listbox" aria-label="Results">
        {items.map((item, i) => (
          <div
            key={item.id}
            id={`pl-${i}`}
            class={i === at ? 'mi sel' : 'mi'}
            role="option"
            aria-selected={i === at}
            tabIndex={-1}
            onClick={() => run(item)}
            onKeyDown={() => {}}
          >
            <Icon name={item.icon ?? 'right'} />
            <span class="cut">{item.title}</span>
            {item.key && <span class="k">{item.key}</span>}
            <span class="where s m">{item.group}</span>
            {item.keys && <kbd>{formatKeys(item.keys, isMac())}</kbd>}
          </div>
        ))}
        {items.length === 0 && <p class="empty">Nothing has this name.</p>}
      </div>
    </Dialog>
  )
}

export function Palette() {
  return paletteOpen.value ? <Search /> : null
}

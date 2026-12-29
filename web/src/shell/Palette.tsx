import { signal } from '@preact/signals'
import { useEffect, useRef, useState } from 'preact/hooks'
import { Dialog } from '../ui/Dialog'
import { Icon } from '../ui/Icon'
import { formatKeys, isMac } from './keys'
import { type PaletteRow, PaletteSearch, type PaletteView } from './paletteModel'
import { type Command, type NavEntry, pageCommands, registry } from './registry'
import { navigate } from './router'

// A text opens the palette with this text in the field.
export const paletteOpen = signal<boolean | string>(false)

function fromCommand(group: string, c: Command): PaletteRow {
  return { id: `cmd:${c.id}`, title: c.title, group, icon: c.icon, keys: c.keys, run: () => c.run() }
}

function fromNav(e: NavEntry): PaletteRow {
  return { id: `page:${e.id}`, title: e.label, group: 'Page', icon: e.icon, run: () => navigate(e.to) }
}

// The commands of the page that shows, all other commands, and the pages.
function ownRows(): PaletteRow[][] {
  const page = pageCommands.value
  return [
    page.map((c) => fromCommand('This page', c)),
    registry()
      .commands.filter((c) => c.id !== 'shell.search' && !page.some((p) => p.id === c.id))
      .map((c) => fromCommand('Command', c)),
    registry().nav.value.map(fromNav),
  ]
}

function useSearch(first: string): PaletteSearch {
  const [, setAnswers] = useState(0)
  const [search] = useState(() => {
    const made = new PaletteSearch(registry().sources, navigate, () => setAnswers((n) => n + 1))
    made.ask(first)
    return made
  })
  useEffect(() => () => search.stop(), [search])
  return search
}

// What a screen reader tells. While an answer is not here, a list with rows says nothing.
function said(query: string, { rows, busy, failed }: PaletteView): string {
  if (!query.trim()) return ''
  if (busy) return rows.length ? '' : 'Searching…'
  const count = rows.length === 1 ? '1 result' : `${rows.length || 'No'} results`
  return [...failed.map(failure), count].join(' ')
}

const failure = (group: string) => `The search of the ${group.toLowerCase()} failed.`

function Search({ first }: { first: string }) {
  const [query, setQuery] = useState(first)
  const [chosen, setChosen] = useState<string>() // the row that the user moved to, else the first
  const enter = useRef(false) // Enter came before the answer
  const list = useRef<HTMLDivElement>(null)
  const search = useSearch(first)
  const view = search.view(ownRows())
  const { rows, busy, moving, failed } = view
  const at = Math.max(
    0,
    rows.findIndex((r) => r.id === chosen),
  )
  const close = () => {
    paletteOpen.value = false
  }
  const run = (row: PaletteRow | undefined) => {
    if (!row) return
    close()
    // After the dialog closes and gives the focus back.
    setTimeout(() => row.run())
  }
  const move = (by: number) => {
    enter.current = false
    setChosen(rows[(at + by + rows.length) % rows.length]?.id)
  }
  useEffect(() => {
    list.current?.querySelector(`#pl-${at}`)?.scrollIntoView({ block: 'nearest' })
  }, [at, chosen])
  useEffect(() => {
    if (enter.current && !moving) run(rows[at])
  }, [moving])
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
          aria-activedescendant={rows.length ? `pl-${at}` : undefined}
          placeholder="Search or run a command"
          autoComplete="off"
          autoFocus
          value={query}
          onInput={(e) => {
            enter.current = false
            search.ask(e.currentTarget.value)
            setQuery(e.currentTarget.value)
            setChosen(undefined)
          }}
          onKeyDown={(e) => {
            // Enter and the arrows of an input method are not for the list.
            if (e.isComposing) return
            if (e.key === 'ArrowDown') move(1)
            else if (e.key === 'ArrowUp') move(-1)
            else if (e.key === 'Enter') {
              if (moving && !chosen) enter.current = true
              else run(rows[at])
            } else return
            e.preventDefault()
          }}
        />
        <kbd>Esc</kbd>
      </div>
      <div ref={list} class="list" id="pl" role="listbox" aria-label="Results">
        {failed.map((group) => (
          <p key={group} class="failed">
            {failure(group)}
          </p>
        ))}
        {rows.map((row, i) => (
          <div
            key={row.id}
            id={`pl-${i}`}
            class="mi"
            role="option"
            aria-selected={i === at}
            tabIndex={-1}
            onClick={() => run(row)}
            onKeyDown={() => {}}
          >
            <Icon name={row.icon ?? 'right'} />
            <span class="cut">{row.title}</span>
            {row.key && <span class="k">{row.key}</span>}
            {row.state && <span class="s m state">{row.state}</span>}
            <span class="where s m">{row.group}</span>
            {row.keys && <kbd>{formatKeys(row.keys, isMac())}</kbd>}
          </div>
        ))}
        {rows.length === 0 && (busy || !failed.length) && (
          <p class="empty">{busy ? 'Searching…' : 'Nothing has this name.'}</p>
        )}
      </div>
      <div class="sr" role="status">
        {said(query, view)}
      </div>
    </Dialog>
  )
}

export function Palette() {
  const open = paletteOpen.value
  return open === false ? null : <Search first={open === true ? '' : open} />
}

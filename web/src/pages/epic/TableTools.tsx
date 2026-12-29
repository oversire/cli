// The row of controls of an epic table.
import type { Signal } from '@preact/signals'
import type { ComponentChildren } from 'preact'
import { useEffect, useRef, useState } from 'preact/hooks'
import { arrival, setQuery } from '../../shell/router'
import { Button } from '../../ui/Button'
import { Select } from '../../ui/Select'
import { TextInput } from '../../ui/TextInput'
import {
  type Option,
  openView,
  optionsOf,
  savedView,
  type TableView,
  type ViewSpec,
  viewQuery,
} from './tableView'

// The text and the part of each table, for the last epic only. The key is the preference of the table.
const held = new WeakMap<Signal<string>, { epic: string; q: string; part: string }>()

type ViewOf<T> = { epic: string; spec: ViewSpec<T>; saved: Signal<string>; query: URLSearchParams }

export function useTableView<T>({ epic, spec, saved, query }: ViewOf<T>) {
  const [view, setView] = useState(() => {
    const last = held.get(saved)
    return openView(spec, {
      query,
      saved: saved.peek(),
      ...(last?.epic === epic && { held: last }),
      back: Boolean(arrival.peek()?.restore),
    })
  })
  // The URL follows after the last key: WebKit limits the changes of the history.
  useEffect(() => {
    held.set(saved, { epic, q: view.q, part: view.part })
    const timer = setTimeout(() => setQuery(viewQuery(spec, view)), 250)
    return () => clearTimeout(timer)
  }, [view])
  const set = (patch: Partial<TableView>) => {
    const next = { ...view, ...patch }
    setView(next)
    if ('sort' in patch || 'state' in patch) saved.value = savedView(spec, next)
  }
  const reset = () => {
    setView({ q: '', part: '', state: '', sort: spec.first })
    saved.value = ''
  }
  return { view, set, reset }
}

type Props<T> = {
  word: 'items' | 'changes'
  partWord: string
  rows: T[]
  shown: number
  spec: ViewSpec<T>
  view: TableView
  set(patch: Partial<TableView>): void
  reset(): void
  children?: ComponentChildren
}

const choices = (any: string, list: Option[]) => [
  { value: '', label: any },
  ...list.map((o) => ({ value: o.value, label: `${o.label} (${o.count})` })),
]

export function TableTools<T>(props: Props<T>) {
  const { word, partWord, rows, shown, spec, view, set, reset, children } = props
  const tools = useRef<HTMLDivElement>(null)
  const { states, parts } = optionsOf(rows, spec, view)
  const changed = Object.values(viewQuery(spec, view)).some(Boolean)
  const direction = view.sort.down ? 'High to low' : 'Low to high'
  const noun = rows.length === 1 ? word.slice(0, -1) : word
  const clear = () => {
    reset()
    tools.current?.querySelector('input')?.focus()
  }
  return (
    <div class="tools epic-tools" ref={tools}>
      <TextInput
        type="search"
        aria-label={`Filter the ${word}`}
        placeholder={`Filter the ${word}`}
        value={view.q}
        onInput={(e) => set({ q: e.currentTarget.value })}
      />
      <Select
        aria-label="State"
        value={view.state}
        onChange={(e) => set({ state: e.currentTarget.value })}
        options={choices('Any state', states)}
      />
      <Select
        aria-label={partWord}
        value={view.part}
        onChange={(e) => set({ part: e.currentTarget.value })}
        options={choices(`Any ${partWord.toLowerCase()}`, parts)}
      />
      <span class="f">
        <span class="s m">Order</span>
        <Select
          aria-label="Order"
          value={view.sort.by}
          onChange={(e) => {
            const by = e.currentTarget.value
            set({ sort: { by, down: Boolean(spec.orders.find((o) => o.id === by)?.down) } })
          }}
          options={spec.orders.map((o) => ({ value: o.id, label: o.label }))}
        />
        <Button
          small
          class="ic"
          aria-label={direction}
          title={direction}
          onClick={() => set({ sort: { by: view.sort.by, down: !view.sort.down } })}
        >
          {view.sort.down ? '↓' : '↑'}
        </Button>
      </span>
      {changed && (
        <Button small kind="ghost" onClick={clear}>
          Reset
        </Button>
      )}
      <span class="grow" />
      <span class="s m" aria-live="polite">
        {shown === rows.length ? `${shown} ${noun}` : `${shown} of ${rows.length} ${noun}`}
      </span>
      {children}
    </div>
  )
}

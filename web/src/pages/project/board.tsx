// The tab "Board" of a project: one column for each state. A drag or Shift and an arrow key moves a card.
import { canWrite } from '../../api/session'
import type { ItemRow } from '../../api/wire/work'
import type { RouteProps } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { announce } from '../../ui/announce'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Select } from '../../ui/Select'
import { STATE_WORDS, StatusGlyph } from '../../ui/StatusGlyph'
import { ItemMenu, io } from '../work-kit/ItemMenu'
import { type Marks, rowState } from '../work-kit/item'
import { moveItem } from '../work-kit/state'
import { useItems, useMarks, useStates } from './data'
import { columns, neighbor, type State } from './model'

type Move = (item: ItemRow, to: State | undefined) => void

// The card goes to a new column, so the page gives it the focus again.
function focusCard(key: string): void {
  requestAnimationFrame(() => {
    if (document.activeElement !== document.body) return
    document.querySelector<HTMLElement>(`[data-fid="${CSS.escape(`card:${key}`)}"]`)?.focus()
  })
}

type CardProps = { item: ItemRow; marks: Marks; states: State[]; move: Move; changed(): void }

function Card({ item, marks, states, move, changed }: CardProps) {
  const state = rowState(item, marks)
  return (
    <li
      class="row project-card"
      draggable={canWrite.value}
      onDragStart={(e) => e.dataTransfer?.setData('text/plain', item.key)}
    >
      <StatusGlyph state={state} label={STATE_WORDS[state]} />
      <div class="two">
        <Link
          to={`item/${item.key}`}
          class="lk"
          data-fid={`card:${item.key}`}
          onKeyDown={(e) => {
            const step = e.key === 'ArrowLeft' ? -1 : e.key === 'ArrowRight' ? 1 : 0
            if (!step || !e.shiftKey || !canWrite.value) return
            e.preventDefault()
            move(item, neighbor(states, item.statusId, step))
          }}
        >
          {item.title}
        </Link>
        <span class="k">{item.key}</span>
      </div>
      <span class="act h">
        <ItemMenu item={item} changed={changed} />
      </span>
    </li>
  )
}

export function Board({ params, query }: RouteProps) {
  const key = (params.key ?? '').toUpperCase()
  const items = useItems(key)
  const states = useStates(key)
  const marks = useMarks(key)
  const changed = () => void items.reload()

  const move: Move = (item, to) => {
    if (!to || to.id === item.statusId) return
    let said = false
    const from = { id: item.statusId ?? '', name: item.status ?? '' }
    void moveItem(io, item.key, from, to, () => {
      // The second call is from "Undo".
      if (!said) announce(`${item.key} is ${to.name}`)
      said = true
      void items.reload().then(() => focusCard(item.key))
      setQuery({ col: to.id })
    })
  }

  return (
    <Loaded of={states}>
      {(list) => (
        <Loaded of={items.open}>
          {() => {
            const cols = columns(list, items.rows)
            const shown = cols.find((c) => c.id === query.get('col')) ?? cols[0]
            return (
              <>
                {canWrite.value && <p class="s m">Drag a card, or press Shift and Left or Right on it.</p>}
                <div class="project-phone">
                  <Select
                    aria-label="State"
                    value={shown?.id ?? ''}
                    onChange={(e) => setQuery({ col: e.currentTarget.value })}
                    options={cols.map((c) => ({ value: c.id, label: `${c.title} (${c.rows.length})` }))}
                  />
                </div>
                {items.more && <p class="s m">The board does not have all items.</p>}
                <div class="project-board">
                  {cols.map((col) => (
                    <section
                      key={col.id}
                      class={col === shown ? 'on' : undefined}
                      aria-label={col.title}
                      onDragOver={(e) => canWrite.value && e.preventDefault()}
                      onDrop={(e) => {
                        e.preventDefault()
                        const dragged = e.dataTransfer?.getData('text/plain')
                        const item = items.rows.find((r) => r.key === dragged)
                        if (item) move(item, { id: col.id, name: col.title })
                      }}
                    >
                      <h2 class="sec">
                        {col.title}
                        <span class="count">{col.rows.length}</span>
                      </h2>
                      <ul class="rows">
                        {col.rows.map((item) => (
                          <Card
                            key={item.key}
                            item={item}
                            marks={marks}
                            states={list}
                            move={move}
                            changed={changed}
                          />
                        ))}
                      </ul>
                    </section>
                  ))}
                </div>
              </>
            )
          }}
        </Loaded>
      )}
    </Loaded>
  )
}

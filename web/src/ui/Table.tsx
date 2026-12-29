import type { ComponentChildren } from 'preact'
import { useKeptFocus } from './roving'

export type Sort = { by: string; down: boolean }

export type Column<T> = {
  id: string
  label: string
  width?: number // px. A column with no width takes the rest.
  num?: boolean // right aligned, and its first sort is the largest first
  sortable?: boolean
  // main is the name, and its link covers the row. stat and acts have no text in the header.
  look?: 'main' | 'stat' | 'acts'
  cell(row: T): ComponentChildren
}

type Props<T> = {
  label: string
  columns: Column<T>[]
  rows: T[]
  rowKey(row: T): string
  sort?: Sort
  onSort?(sort: Sort): void
  class?: string
}

const LOOKS = { main: 'main', stat: 'stat', acts: 'acts-c' }

const classOf = <T,>(c: Column<T>) => [c.look && LOOKS[c.look], c.num && 'num'].filter(Boolean).join(' ')

type HeadProps<T> = Pick<Props<T>, 'sort' | 'onSort'> & { column: Column<T> }

// A sortable header is a button, and its cell tells the direction.
function Head<T>({ column: c, sort, onSort }: HeadProps<T>) {
  const by = sort?.by === c.id ? sort : undefined
  const button = () => (
    <button type="button" onClick={() => onSort?.({ by: c.id, down: by ? !by.down : !!c.num })}>
      {c.label}
      <span class="ar" aria-hidden="true">
        {by && (by.down ? '↓' : '↑')}
      </span>
    </button>
  )
  const quiet = c.look === 'stat' || c.look === 'acts'
  return (
    <th
      class={classOf(c)}
      data-l={c.label}
      style={c.width ? { width: `${c.width}px` } : undefined}
      aria-sort={by && (by.down ? 'descending' : 'ascending')}
    >
      {quiet ? <span class="sr">{c.label}</span> : c.sortable ? button() : c.label}
    </th>
  )
}

// A table with a header that stays. The shell moves between rows with Up and Down.
export function Table<T>({ label, columns, rows, rowKey, sort, onSort, class: more }: Props<T>) {
  const keep = useKeptFocus<HTMLTableSectionElement>('tbody tr', '.lk')
  return (
    <table class={more ? `grid ${more}` : 'grid'} aria-label={label}>
      <thead>
        <tr>
          {columns.map((c) => (
            <Head key={c.id} column={c} {...(sort && { sort })} {...(onSort && { onSort })} />
          ))}
        </tr>
      </thead>
      <tbody {...keep}>
        {rows.map((row) => (
          <tr key={rowKey(row)}>
            {columns.map((c) => (
              <td key={c.id} class={classOf(c)} data-l={c.label}>
                {c.cell(row)}
              </td>
            ))}
          </tr>
        ))}
      </tbody>
    </table>
  )
}

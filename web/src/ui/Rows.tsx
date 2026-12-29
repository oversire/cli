import { type ComponentChildren, createContext, type VNode } from 'preact'
import { useContext } from 'preact/hooks'
import type { Cols } from './columns'
import { Link } from './Link'
import { useKeptFocus } from './roving'
import { STATE_WORDS, StatusGlyph, type StatusKind } from './StatusGlyph'

const Aligned = createContext(false)

// A list of rows. The shell moves between rows with Up and Down. With cols, the rows share their columns.
export function Rows({ label, cols, children }: { label: string; cols?: Cols; children: ComponentChildren }) {
  const keep = useKeptFocus<HTMLUListElement>('.row', '.lk')
  return (
    <Aligned.Provider value={!!cols}>
      <ul class={cols ? `rows cols c-${cols}` : 'rows'} aria-label={label} {...keep}>
        {children}
      </ul>
    </Aligned.Provider>
  )
}

type RowProps = {
  id: string // the data-fid of the link, so Back gives the focus back
  to: string
  title: string
  state?: StatusKind
  k?: string // the key of the item
  sub?: ComponentChildren // a second line
  actions?: ComponentChildren // show on hover and focus, and always on a phone
  showActions?: boolean
  end?: ComponentChildren
  selected?: boolean
  onSelect?(checked: boolean): void // with it, a checkbox shows and Space selects
  // In a list with cols only. There a prop that is given has its column, also when it is empty.
  lead?: ComponentChildren // in place of the state glyph
  ticket?: string // the ticket of a row that is not a ticket
  cells?: ComponentChildren[]
}

type ColumnsProps = RowProps & { glyph: ComponentChildren; link: VNode; act: VNode }

// The parts of a row in the order of its columns.
function Columns({ glyph, lead, k, link, end, sub, ticket, cells, actions, act }: ColumnsProps) {
  return (
    <>
      {lead === undefined ? glyph : <span class="lead">{lead}</span>}
      {k !== undefined && <span class="k">{k}</span>}
      <div class="two">
        <div class="title">
          {link}
          {end}
        </div>
        {sub && <div class="s m cut">{sub}</div>}
      </div>
      {ticket !== undefined && <span class="k">{ticket}</span>}
      {cells?.map((cell, n) => (
        <span key={n} class="cell s m">
          {cell}
        </span>
      ))}
      {actions !== undefined && act}
    </>
  )
}

// The link of the title covers the row. Key each Row by a stable id.
export function Row(props: RowProps) {
  const { id, to, title, state, k, sub, actions, showActions, end, selected, onSelect } = props
  const aligned = useContext(Aligned)
  const link = (
    <Link
      to={to}
      class="lk"
      data-fid={id}
      onKeyDown={(e) => {
        if (e.key !== ' ' || !onSelect) return
        e.preventDefault()
        onSelect(!selected)
      }}
    >
      {title}
    </Link>
  )
  const key = k && <span class="k">{k}</span>
  const glyph = state && <StatusGlyph state={state} label={STATE_WORDS[state]} />
  const check = onSelect && (
    <input
      type="checkbox"
      class="ck"
      aria-label={`Select ${title}`}
      checked={selected ?? false}
      onChange={(e) => onSelect(e.currentTarget.checked)}
    />
  )
  const look = `row${sub ? ' tall' : ''}${selected ? ' sel' : ''}`
  const act = <span class={showActions ? 'act' : 'act h'}>{actions}</span>
  if (aligned)
    return (
      <li class={look}>
        {check}
        <Columns {...props} glyph={glyph} link={link} act={act} />
      </li>
    )
  return (
    <li class={look}>
      {check}
      {glyph}
      {sub ? (
        <div class="two">
          <div class="f">
            {link}
            {key}
          </div>
          <div class="s m cut">{sub}</div>
        </div>
      ) : (
        <>
          {link}
          {key}
          <span class="grow" />
        </>
      )}
      {actions && act}
      {end}
    </li>
  )
}

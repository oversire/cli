import type { ComponentChildren } from 'preact'
import { Link } from './Link'
import { useKeptFocus } from './roving'
import { STATE_WORDS, StatusGlyph, type StatusKind } from './StatusGlyph'

// A list of rows. The shell moves between rows with Up and Down.
export function Rows({ label, children }: { label: string; children: ComponentChildren }) {
  const keep = useKeptFocus<HTMLUListElement>('.row', '.lk')
  return (
    <ul class="rows" aria-label={label} {...keep}>
      {children}
    </ul>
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
}

// The link of the title covers the row. Key each Row by a stable id.
export function Row(props: RowProps) {
  const { id, to, title, state, k, sub, actions, showActions, end, selected, onSelect } = props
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
  return (
    <li class={`row${sub ? ' tall' : ''}${selected ? ' sel' : ''}`}>
      {onSelect && (
        <input
          type="checkbox"
          class="ck"
          aria-label={`Select ${title}`}
          checked={selected ?? false}
          onChange={(e) => onSelect(e.currentTarget.checked)}
        />
      )}
      {state && <StatusGlyph state={state} label={STATE_WORDS[state]} />}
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
      {actions && <span class={showActions ? 'act' : 'act h'}>{actions}</span>}
      {end}
    </li>
  )
}

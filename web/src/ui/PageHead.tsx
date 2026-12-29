import type { ComponentChildren } from 'preact'
import { useLayoutEffect } from 'preact/hooks'
import { setTitle } from '../shell/title'
import { Link } from './Link'

type Props = {
  title: string
  name?: string // the title of the tab, when the title does not name the page enough
  mark?: ComponentChildren // below the title, of the title itself
  answer?: ComponentChildren // the one line that answers the question of the page
  actions?: ComponentChildren
  crumb?: { to: string; label: string }[]
}

// Each view draws this on the first paint, also while it loads: the shell moves the focus to the h1.
export function PageHead({ title, name = title, mark, answer, actions, crumb }: Props) {
  useLayoutEffect(() => setTitle({ title: name }), [name])
  return (
    <header>
      {crumb && (
        <nav class="crumb" aria-label="Breadcrumb">
          {crumb.map((c) => (
            <Link key={c.to} to={c.to}>
              {c.label}
            </Link>
          ))}
        </nav>
      )}
      <div class="hd">
        <div class="grow">
          <h1 tabIndex={-1}>{title}</h1>
          {mark}
          {answer && <p>{answer}</p>}
        </div>
        {actions && <div class="acts">{actions}</div>}
      </div>
    </header>
  )
}

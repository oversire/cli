// A row of a list that has controls and no link, and the command that a person copies.
import type { ComponentChildren } from 'preact'
import { useRef } from 'preact/hooks'
import { announce } from '../../../ui/announce'
import { Button } from '../../../ui/Button'
import type { Cols } from '../../../ui/columns'

// With "block", the controls of a row stand below its title. With cols, the rows share their columns.
export function Lines({
  label,
  block,
  cols,
  children,
}: {
  label: string
  block?: boolean
  cols?: Cols
  children: ComponentChildren
}) {
  const kind = cols ? `mch cols c-${cols}` : block ? 'mch block' : 'mch'
  return (
    <ul class={`rows ${kind}`} aria-label={label}>
      {children}
    </ul>
  )
}

type Props = {
  title: string
  tags?: ComponentChildren
  sub?: ComponentChildren
  cells?: ComponentChildren[] // in a list with cols. The controls are its last column.
  children?: ComponentChildren
}

export function Line({ title, tags, sub, cells, children }: Props) {
  return (
    <li class={cells && !sub ? 'row' : 'row tall'}>
      <div class="two">
        <div class="f wrap">
          <span class="name">{title}</span>
          {tags}
        </div>
        {sub && <div class="s m">{sub}</div>}
      </div>
      {cells?.map((cell, n) => (
        <span key={n} class="cell s m">
          {cell}
        </span>
      ))}
      {cells ? <span class="act">{children}</span> : children}
    </li>
  )
}

export function Command({ text }: { text: string }) {
  const code = useRef<HTMLElement>(null)
  // The clipboard API does not work on plain HTTP: select the text and copy it.
  const copy = () => {
    const range = document.createRange()
    if (code.current) range.selectNodeContents(code.current)
    getSelection()?.removeAllRanges()
    getSelection()?.addRange(range)
    if (document.execCommand('copy')) announce('Copied')
  }
  return (
    <div class="f wrap">
      <code ref={code} class="grow cmd">
        {text}
      </code>
      <Button small icon="copy" onClick={copy}>
        Copy
      </Button>
    </div>
  )
}

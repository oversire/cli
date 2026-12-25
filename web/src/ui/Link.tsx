import type { JSX } from 'preact'
import { href, navigate } from '../shell/router'

export type LinkProps = Omit<JSX.IntrinsicElements['a'], 'href' | 'class' | 'role'> & {
  to: string
  class?: string
}

// A link to a page of the app. A click with a modifier key goes to the browser.
export function Link({ to, onClick, ...rest }: LinkProps) {
  return (
    <a
      {...rest}
      href={href(to)}
      onClick={(e) => {
        onClick?.(e)
        if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
        e.preventDefault()
        navigate(to)
      }}
    />
  )
}

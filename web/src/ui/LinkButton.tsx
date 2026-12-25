import { type ButtonLook, buttonClass } from './Button'
import { Icon } from './Icon'
import { Link, type LinkProps } from './Link'

export function LinkButton({
  kind,
  small,
  icon,
  class: more,
  children,
  ...rest
}: Omit<LinkProps, 'children' | 'icon'> & ButtonLook) {
  return (
    <Link {...(rest as LinkProps)} class={buttonClass(kind, small, more)}>
      {icon && <Icon name={icon} />}
      {children}
    </Link>
  )
}

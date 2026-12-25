import type { ComponentChildren, JSX } from 'preact'
import { Icon, type IconName } from './Icon'

export type ButtonKind = 'default' | 'main' | 'ghost' | 'risk'
export type ButtonLook = { kind?: ButtonKind; small?: boolean; icon?: IconName; children?: ComponentChildren }

export function buttonClass(kind: ButtonKind = 'default', small = false, more = ''): string {
  return ['btn', kind === 'default' ? '' : kind, small ? 'sm' : '', more].filter(Boolean).join(' ')
}

export type ButtonProps = Omit<JSX.IntrinsicElements['button'], 'class' | 'children' | 'icon'> &
  ButtonLook & { class?: string }

export function Button({ kind, small, icon, class: more, children, ...rest }: ButtonProps) {
  return (
    <button
      type="button"
      {...(rest as JSX.IntrinsicElements['button'])}
      class={buttonClass(kind, small, more)}
    >
      {icon && <Icon name={icon} />}
      {children}
    </button>
  )
}

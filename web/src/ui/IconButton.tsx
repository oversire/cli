import type { JSX } from 'preact'
import { buttonClass } from './Button'
import { Icon, type IconName } from './Icon'

type Props = Omit<JSX.IntrinsicElements['button'], 'class' | 'icon' | 'label'> & {
  icon: IconName
  label: string // the accessible name and the tooltip
  small?: boolean
  class?: string
}

export function IconButton({ icon, label, small, class: more, ...rest }: Props) {
  return (
    <button
      type="button"
      {...(rest as JSX.IntrinsicElements['button'])}
      class={buttonClass('ghost', small, more ? `ic ${more}` : 'ic')}
      aria-label={label}
      title={label}
    >
      <Icon name={icon} />
    </button>
  )
}

import type { JSX } from 'preact'

type Props = Omit<JSX.IntrinsicElements['input'], 'type' | 'class' | 'checked' | 'onChange' | 'label'> & {
  label: string
  checked: boolean
  onChange(checked: boolean): void
}

// On or off. The place of the knob shows the state, not only the color.
export function Switch({ label, checked, onChange, ...rest }: Props) {
  return (
    <label class="ctl">
      <span class="grow">{label}</span>
      <input
        {...(rest as object)}
        type="checkbox"
        role="switch"
        checked={checked}
        aria-checked={checked}
        class="sw"
        onChange={(e) => onChange(e.currentTarget.checked)}
      />
    </label>
  )
}

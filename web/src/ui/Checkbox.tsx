import type { JSX } from 'preact'

type Props = Omit<JSX.IntrinsicElements['input'], 'type' | 'class' | 'checked' | 'onChange' | 'label'> & {
  label: string
  checked: boolean
  onChange(checked: boolean): void
}

export function Checkbox({ label, onChange, ...rest }: Props) {
  return (
    <label class="ctl">
      <input
        {...(rest as object)}
        type="checkbox"
        class="ck"
        onChange={(e) => onChange(e.currentTarget.checked)}
      />
      {label}
    </label>
  )
}

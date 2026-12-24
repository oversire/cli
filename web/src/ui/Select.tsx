import type { JSX } from 'preact'
import { useField } from './Field'

type Props = JSX.IntrinsicElements['select'] & { class?: string; options: { value: string; label: string }[] }

export function Select({ class: more, options, value, ...rest }: Props) {
  const field = useField()
  return (
    <select {...field} {...(rest as JSX.IntrinsicElements['select'])} class={more ? `sel ${more}` : 'sel'}>
      {options.map((o) => (
        <option key={o.value} value={o.value} selected={o.value === value}>
          {o.label}
        </option>
      ))}
    </select>
  )
}

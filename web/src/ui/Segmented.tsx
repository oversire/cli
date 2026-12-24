import { useId } from 'preact/hooks'

export type Option = { value: string; label: string; hint?: string }

type Props = { label: string; options: Option[]; value: string; onChange(value: string): void }

// One of a few. Native radios: the arrows move and select.
export function Segmented({ label, options, value, onChange }: Props) {
  const name = useId()
  return (
    <fieldset class="seg">
      <legend class="sr">{label}</legend>
      {options.map((o) => (
        <label key={o.value} title={o.hint}>
          <input type="radio" name={name} checked={o.value === value} onChange={() => onChange(o.value)} />
          {o.label}
        </label>
      ))}
    </fieldset>
  )
}

import { useId } from 'preact/hooks'
import type { Option } from './Segmented'

type Props = { label: string; options: Option[]; value: string; onChange(value: string): void }

// Radio cards, for a choice that needs a text for each value.
export function Options({ label, options, value, onChange }: Props) {
  const name = useId()
  return (
    <fieldset class="opts">
      <legend class="sr">{label}</legend>
      {options.map((o) => (
        <label key={o.value} class="opt">
          <input type="radio" name={name} checked={o.value === value} onChange={() => onChange(o.value)} />
          <span>
            <b>{o.label}</b>
            {o.hint && <span class="s m">{o.hint}</span>}
          </span>
        </label>
      ))}
    </fieldset>
  )
}

import type { Option } from './Segmented'

type Props = { label: string; options: Option[]; value: string[]; onChange(value: string[]): void }

// Filters. Each chip is on or off on its own.
export function Chips({ label, options, value, onChange }: Props) {
  return (
    <fieldset class="chips">
      <legend class="sr">{label}</legend>
      {options.map((o) => {
        const on = value.includes(o.value)
        return (
          <button
            key={o.value}
            type="button"
            class="chip"
            title={o.hint}
            aria-pressed={on}
            onClick={() => onChange(on ? value.filter((v) => v !== o.value) : [...value, o.value])}
          >
            {o.label}
          </button>
        )
      })}
    </fieldset>
  )
}

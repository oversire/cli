import { canWrite } from '../../../api/session'
import { Chips } from '../../../ui/Chips'

type Props = {
  label: string
  keys: { value: string; label: string; hint?: string }[]
  on(key: string): boolean
  save(key: string, on: boolean): void
  disabled?: boolean
}

// Some switches of one section, as chips. A click writes its key.
export function ChipSet({ label, keys, on, save, disabled }: Props) {
  const value = keys.map((k) => k.value).filter(on)
  return (
    <fieldset class="gen-set" disabled={disabled || !canWrite.value}>
      <Chips
        label={label}
        options={keys}
        value={value}
        onChange={(next) => {
          const key = keys.find((k) => next.includes(k.value) !== value.includes(k.value))?.value
          if (key) save(key, next.includes(key))
        }}
      />
    </fieldset>
  )
}

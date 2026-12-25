// The controls of a setting row, and what each section gets.
import type { ComponentChildren } from 'preact'
import { useState } from 'preact/hooks'
import { canWrite } from '../../../api/session'
import type { ProjectRow } from '../../../api/wire/work'
import { type Control, SettingRow } from '../frame/SettingRow'
import type { ProjectLocal, ProjectsValue } from './model'

export type SectionProps = {
  project: string // the upper-case identifier
  row: ProjectRow | undefined
  tracker: string // the name of the tracker
  value: ProjectsValue // the section "projects" of the settings book
  local: ProjectLocal
  // Writes one key of the project in the book. null removes it.
  set(path: string[], v: unknown): Promise<boolean>
}

type ToggleProps = { control: Control; checked: boolean; disabled?: boolean; onChange(on: boolean): void }

export function Toggle({ control, checked, disabled, onChange }: ToggleProps) {
  return (
    <input
      {...control}
      type="checkbox"
      role="switch"
      class="sw"
      checked={checked}
      aria-checked={checked}
      disabled={control.disabled || disabled}
      onChange={(e) => onChange(e.currentTarget.checked)}
    />
  )
}

type SwitchProps = {
  label: string
  help?: ComponentChildren
  checked: boolean
  disabled?: boolean
  onChange(on: boolean): void
}

export function SwitchRow({ label, help, ...rest }: SwitchProps) {
  return (
    <SettingRow label={label} help={help}>
      {(control) => <Toggle control={control} {...rest} />}
    </SettingRow>
  )
}

type SelectProps = {
  label: string
  help?: ComponentChildren
  value: string
  options: { value: string; label: string }[]
  disabled?: boolean
  onChange(value: string): void
}

export function SelectRow({ label, help, value, options, disabled, onChange }: SelectProps) {
  return (
    <SettingRow label={label} help={help}>
      {(control) => (
        <select
          {...control}
          class="sel"
          value={value}
          disabled={control.disabled || disabled}
          onChange={(e) => onChange(e.currentTarget.value)}
        >
          {options.map((o) => (
            <option key={o.value} value={o.value} selected={o.value === value}>
              {o.label}
            </option>
          ))}
        </select>
      )}
    </SettingRow>
  )
}

type TextProps = {
  label: string
  help?: ComponentChildren
  value: string
  placeholder?: string
  lines?: number
  onSave(value: string): void
}

// Enter or a move of the focus saves a changed text. A read does not change a text that has the focus.
export function TextRow({ label, help, value, placeholder, lines, onSave }: TextProps) {
  const [draft, setDraft] = useState<string>()
  const Tag = lines ? 'textarea' : 'input'
  return (
    <SettingRow label={label} help={help}>
      {(control) => (
        <Tag
          {...control}
          class={lines ? 'ta' : 'inp'}
          {...(lines ? { rows: lines } : { type: 'text' })}
          placeholder={placeholder}
          value={draft ?? value}
          onFocus={() => setDraft(value)}
          onInput={(e: { currentTarget: { value: string } }) => setDraft(e.currentTarget.value)}
          onChange={(e: { currentTarget: { value: string } }) => onSave(e.currentTarget.value.trim())}
          onBlur={() => setDraft(undefined)}
        />
      )}
    </SettingRow>
  )
}

export function EditInTracker({ row, tracker }: Pick<SectionProps, 'row' | 'tracker'>) {
  if (!row) return null
  return (
    <p class="s">
      <a href={row.url} target="_blank" rel="noopener noreferrer">
        Edit in {tracker}
      </a>
    </p>
  )
}

// Shows its children only to a browser that can write.
export function CanWrite({ children }: { children: ComponentChildren }) {
  return canWrite.value ? children : null
}

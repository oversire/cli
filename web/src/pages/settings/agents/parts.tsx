// The rows and the fields that the pages of this part share.
import type { ComponentChildren } from 'preact'
import { useId, useState } from 'preact/hooks'
import { canWrite } from '../../../api/session'
import { Button } from '../../../ui/Button'
import { Checkbox } from '../../../ui/Checkbox'
import { IconButton } from '../../../ui/IconButton'
import { listKeys } from '../../../ui/roving'
import { Select } from '../../../ui/Select'
import { StatusGlyph } from '../../../ui/StatusGlyph'
import { SettingRow, useDraft } from '../frame/SettingRow'
import type { EnvDraft, Opt } from './model'

type RowProps = { label: string; help?: ComponentChildren }

export function SwitchRow({ label, help, checked, onChange }: RowProps & ToggleProps) {
  return (
    <SettingRow label={label} help={help}>
      {(c) => (
        <input
          {...c}
          type="checkbox"
          role="switch"
          class="sw"
          checked={checked}
          aria-checked={checked}
          onChange={(e) => onChange(e.currentTarget.checked)}
        />
      )}
    </SettingRow>
  )
}
type ToggleProps = { checked: boolean; onChange(checked: boolean): void }

type PickProps = RowProps & { value: string; options: Opt[]; onPick(value: string): void }

export function PickRow({ label, help, value, options, onPick }: PickProps) {
  return (
    <SettingRow label={label} help={help}>
      {(c) => (
        <Select {...c} options={options} value={value} onChange={(e) => onPick(e.currentTarget.value)} />
      )}
    </SettingRow>
  )
}

type TextProps = RowProps & {
  value: string
  onSave(value: string): void
  type?: 'text' | 'number'
  placeholder?: string
  list?: string
}

// Saves when the field commits: Enter or the loss of the focus.
export function TextRow({ label, help, value, onSave, ...input }: TextProps) {
  const draft = useDraft(value)
  return (
    <SettingRow label={label} help={help}>
      {(c) => (
        <input
          type="text"
          {...c}
          {...input}
          {...draft}
          class="inp"
          onChange={(e) => onSave(e.currentTarget.value)}
        />
      )}
    </SettingRow>
  )
}

type PromptProps = RowProps & { value: string; onSave(value: string): void; onReset?: () => void }

// A long text. It saves when the field loses the focus.
export function PromptRow({ label, help, value, onSave, onReset }: PromptProps) {
  const id = useId()
  const [draft, setDraft] = useState<string>()
  const off = !canWrite.value
  return (
    <div class="fld ag-prompt">
      <div class="f">
        <label class="grow" for={id}>
          {label}
        </label>
        {onReset && (
          <Button small kind="ghost" disabled={off} aria-label={`Reset ${label}`} onClick={onReset}>
            Reset to default
          </Button>
        )}
      </div>
      <textarea
        id={id}
        class="ta"
        rows={4}
        aria-describedby={help ? `${id}-help` : undefined}
        disabled={off}
        value={draft ?? value}
        onFocus={() => setDraft(value)}
        onInput={(e) => setDraft(e.currentTarget.value)}
        onChange={(e) => onSave(e.currentTarget.value)}
        onBlur={() => setDraft(undefined)}
      />
      {help && (
        <p id={`${id}-help`} class="s m">
          {help}
        </p>
      )}
    </div>
  )
}

// Up and Down move between the rows, on the first button of each.
function rowKeys(e: KeyboardEvent) {
  const list = e.currentTarget as HTMLElement
  listKeys(e, [...list.querySelectorAll<HTMLElement>(':scope > li > .act > :first-child')])
}

type ListProps = { label: string; cols?: 'proj' | 'accts'; children: ComponentChildren }

export function List({ label, cols, children }: ListProps) {
  const kind = cols === 'proj' ? 'rows cols c-proj' : cols ? 'rows accts' : 'rows'
  return (
    <ul class={kind} aria-label={label} onKeyDown={rowKeys}>
      {children}
    </ul>
  )
}

type ItemProps = {
  title: ComponentChildren
  sub?: ComponentChildren
  children?: ComponentChildren
  // In a list with the cols "proj": the icon before the name, and the key after it.
  lead?: ComponentChildren
  k?: string
}

// One record of a list: the name, a second line, then the buttons.
export function Item({ title, sub, children, lead, k }: ItemProps) {
  return (
    <li class={k === undefined ? 'row tall ag-row' : 'row tall'}>
      {lead && <span class="lead">{lead}</span>}
      <div class="two">
        <div class="f ag-wrap">{title}</div>
        {sub && <div class="s m">{sub}</div>}
      </div>
      {k !== undefined && <span class="k">{k}</span>}
      {children && <span class="act">{children}</span>}
    </li>
  )
}

// A failure of a form. It stays in the form, because a toast is under a modal dialog.
export function FormError({ text }: { text: string | undefined }) {
  if (!text) return null
  return (
    <p class="s f" role="alert">
      <StatusGlyph state="fail" label="Error" />
      {text}
    </p>
  )
}

type MachinesProps = {
  legend: string
  machines: string[] // of the group
  chosen: string[]
  onChange(chosen: string[]): void
}

// Which machines a record is for. A machine that left the group stays until the user removes it.
export function MachineChecks({ legend, machines, chosen, onChange }: MachinesProps) {
  if (machines.length < 2 && !chosen.length) return null
  return (
    <fieldset class="ag-env" disabled={!canWrite.value}>
      <legend>{legend}</legend>
      <p class="s m">No machine chosen: all machines.</p>
      <div class="f ag-wrap">
        {[...new Set([...machines, ...chosen])].map((m) => (
          <Checkbox
            key={m}
            label={m}
            checked={chosen.includes(m)}
            onChange={(on) => onChange(on ? [...chosen, m] : chosen.filter((x) => x !== m))}
          />
        ))}
      </div>
    </fieldset>
  )
}

type EnvProps = {
  rows: EnvDraft[]
  onChange(rows: EnvDraft[]): void
  // What the home knows about the secret of a key.
  secret(key: string): 'set' | 'not set' | 'save first'
  onSet(key: string): void
}

const SECRET_WORDS = { set: 'Set', 'not set': 'Not set', 'save first': 'Save first, then set the value' }

export function EnvRows({ rows, onChange, secret, onSet }: EnvProps) {
  const off = !canWrite.value
  const change = (at: number, row: Partial<EnvDraft>) =>
    onChange(rows.map((r, i) => (i === at ? { ...r, ...row } : r)))
  return (
    <fieldset class="ag-env" disabled={off}>
      <legend>Environment variables</legend>
      {rows.map((r, i) => (
        // A row has no id of its own: its place is its identity.
        <div key={i} class="ag-var">
          <input
            class="inp ag-key"
            aria-label={`Name of variable ${i + 1}`}
            placeholder="NAME"
            autocomplete="off"
            value={r.key}
            onInput={(e) => change(i, { key: e.currentTarget.value })}
          />
          {r.secret ? (
            <span class="f grow ag-secret">
              <span class="s m">{SECRET_WORDS[secret(r.key.trim())]}</span>
              {secret(r.key.trim()) !== 'save first' && (
                <Button small aria-label={`Set the value of ${r.key}`} onClick={() => onSet(r.key.trim())}>
                  Set value
                </Button>
              )}
            </span>
          ) : (
            <input
              class="inp grow"
              aria-label={`Value of variable ${i + 1}`}
              placeholder="value"
              autocomplete="off"
              value={r.value}
              onInput={(e) => change(i, { value: e.currentTarget.value })}
            />
          )}
          <Checkbox
            label="Secret"
            checked={r.secret}
            onChange={(on) => change(i, { secret: on, value: '' })}
          />
          <IconButton
            small
            icon="x"
            label={`Remove variable ${i + 1}`}
            onClick={() => onChange(rows.filter((_, at) => at !== i))}
          />
        </div>
      ))}
      <div class="f">
        <Button small onClick={() => onChange([...rows, { key: '', value: '', secret: false }])}>
          Add variable
        </Button>
      </div>
    </fieldset>
  )
}

import type { ComponentChildren } from 'preact'
import { useId, useState } from 'preact/hooks'
import { canWrite } from '../../../api/session'

// The attributes that the control of a row gets.
export type Control = { id: string; 'aria-describedby': string | undefined; disabled: boolean }

type Props = { label: string; help?: ComponentChildren; children: (control: Control) => ComponentChildren }

// One setting: the label and the help, then the control. Put the rows in an element with the class "fm".
export function SettingRow({ label, help, children }: Props) {
  const id = useId()
  const helpId = help ? `${id}-help` : undefined
  return (
    <div class="fr">
      <div class="grow">
        <label for={id}>{label}</label>
        {help && (
          <p id={helpId} class="s m">
            {help}
          </p>
        )}
      </div>
      {children({ id, 'aria-describedby': helpId, disabled: !canWrite.value })}
    </div>
  )
}

// The props of a text field. A read does not change the text while the field has the focus.
export function useDraft(value: string) {
  const [draft, setDraft] = useState<string>()
  return {
    value: draft ?? value,
    onFocus: () => setDraft(value),
    onInput: (e: { currentTarget: HTMLInputElement }) => setDraft(e.currentTarget.value),
    onBlur: () => setDraft(undefined),
  }
}

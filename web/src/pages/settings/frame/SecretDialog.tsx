import { useId, useRef, useState } from 'preact/hooks'
import { errorText } from '../../../api/client'
import { Button } from '../../../ui/Button'
import { Dialog } from '../../../ui/Dialog'
import { StatusGlyph } from '../../../ui/StatusGlyph'
import { toast } from '../../../ui/toast'

type Props = { title: string; help?: string; onSave(secret: string): Promise<unknown>; onClose(): void }

// The secret stays only in the field: it is in no state, and the field is empty after the call.
export function SecretDialog({ title, help, onSave, onClose }: Props) {
  const id = useId()
  const field = useRef<HTMLInputElement>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()
  const save = async (input: HTMLInputElement) => {
    const secret = input.value
    input.value = ''
    setBusy(true)
    try {
      await onSave(secret)
      toast({ title: 'Saved in the secret store', state: 'pass' })
      onClose()
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
  }
  return (
    <Dialog title={title} onClose={onClose} width={420}>
      <p class="m" id={`${id}-help`}>
        {help ?? 'The value goes to the secret store of the home machine. This page never shows it again.'}
      </p>
      <form
        class="secret"
        onSubmit={(e) => {
          e.preventDefault()
          if (field.current) void save(field.current)
        }}
      >
        <input
          ref={field}
          type="password"
          class="inp"
          autocomplete="off"
          required
          autoFocus
          aria-label={title}
          aria-describedby={error ? `${id}-help ${id}-error` : `${id}-help`}
        />
        {error && (
          <p id={`${id}-error`} class="s f" role="alert">
            <StatusGlyph state="fail" label="Error" />
            {error}
          </p>
        )}
        <div class="f end">
          <Button kind="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" kind="main" disabled={busy}>
            Save
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

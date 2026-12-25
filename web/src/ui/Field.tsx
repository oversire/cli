import { type ComponentChildren, createContext } from 'preact'
import { useContext, useId } from 'preact/hooks'
import { StatusGlyph } from './StatusGlyph'

type FieldLink = { id: string; 'aria-describedby': string | undefined; 'aria-invalid': boolean | undefined }

const FieldContext = createContext<FieldLink | undefined>(undefined)

// The attributes that join a control to the label, the hint and the error of its Field.
export const useField = () => useContext(FieldContext)

type Props = { label: string; hint?: string; error?: string | undefined; children: ComponentChildren }

export function Field({ label, hint, error, children }: Props) {
  const id = useId()
  const link: FieldLink = {
    id,
    'aria-describedby': [hint && `${id}-hint`, error && `${id}-error`].filter(Boolean).join(' ') || undefined,
    'aria-invalid': error ? true : undefined,
  }
  return (
    <div class="fld">
      <label for={id}>{label}</label>
      <FieldContext.Provider value={link}>{children}</FieldContext.Provider>
      {hint && (
        <p id={`${id}-hint`} class="s m">
          {hint}
        </p>
      )}
      {error && (
        <p id={`${id}-error`} class="s f">
          <StatusGlyph state="fail" />
          {error}
        </p>
      )}
    </div>
  )
}

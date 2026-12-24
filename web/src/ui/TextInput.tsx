import type { JSX } from 'preact'
import { useField } from './Field'

export function TextInput({ class: more, ...rest }: JSX.IntrinsicElements['input'] & { class?: string }) {
  const field = useField()
  return (
    <input
      type="text"
      {...field}
      {...(rest as JSX.IntrinsicElements['input'])}
      class={more ? `inp ${more}` : 'inp'}
    />
  )
}

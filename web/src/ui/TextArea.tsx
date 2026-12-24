import type { JSX } from 'preact'
import { useField } from './Field'

export function TextArea({ class: more, ...rest }: JSX.IntrinsicElements['textarea'] & { class?: string }) {
  const field = useField()
  return (
    <textarea
      {...field}
      {...(rest as JSX.IntrinsicElements['textarea'])}
      class={more ? `ta ${more}` : 'ta'}
    />
  )
}

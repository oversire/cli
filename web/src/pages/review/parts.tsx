// Small parts that more than one view of the desk draws.
import { useEffect, useRef } from 'preact/hooks'
import { errorText } from '../../api/client'
import type { ReviewFile } from '../../api/wire/review'
import { buttonClass } from '../../ui/Button'
import { Icon } from '../../ui/Icon'
import { copy } from '../../ui/LogView'
import { toast } from '../../ui/toast'
import { isLoopback } from './model'

export async function copyText(text: string, done: string): Promise<void> {
  try {
    await copy(text)
    toast({ title: done, state: 'pass' })
  } catch (err) {
    toast({ title: errorText(err), state: 'fail' })
  }
}

// The opener of a dialog can be gone at the close, for example Merge after a merge. The focus then
// goes to the title of the page. After an answer, the button that had the focus is off or gone: the focus
// goes to the main button of the footer.
export function useDialogFocus(answer: unknown) {
  const foot = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (answer) foot.current?.querySelector<HTMLElement>('.main')?.focus()
  }, [answer])
  useEffect(
    () => () =>
      queueMicrotask(() => {
        if (document.activeElement === document.body)
          document.querySelector<HTMLElement>('.sheet h1')?.focus()
      }),
    [],
  )
  return foot
}

export function ArborLink({ url, label }: { url: string; label: string }) {
  return (
    <a
      class={buttonClass('default', true)}
      href={url}
      target="_blank"
      rel="noopener noreferrer"
      title={isLoopback(url) ? undefined : 'Needs your Tailscale network'}
    >
      <Icon name="link" />
      {label}
    </a>
  )
}

export function Counts({ file }: { file: ReviewFile }) {
  if (file.binary) return <span class="k">binary</span>
  return (
    <span class="k rv-counts">
      <span>+{file.added}</span> <span>−{file.removed}</span>
    </span>
  )
}

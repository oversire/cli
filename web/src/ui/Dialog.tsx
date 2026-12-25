import type { ComponentChildren } from 'preact'
import { useId, useLayoutEffect, useRef } from 'preact/hooks'

type Props = {
  title: string
  onClose(): void
  width?: number
  class?: string
  children: ComponentChildren
}

// A native modal dialog. Esc and a click outside close it. The focus goes back to the opener.
export function Dialog({ title, onClose, width = 480, class: more, children }: Props) {
  const ref = useRef<HTMLDialogElement>(null)
  const id = useId()
  useLayoutEffect(() => {
    const opener = document.activeElement
    const dialog = ref.current
    dialog?.showModal()
    return () => {
      dialog?.close()
      if (opener instanceof HTMLElement && opener.isConnected) opener.focus()
    }
  }, [])
  return (
    // biome-ignore lint/a11y/useKeyWithClickEvents: Esc closes a native dialog
    <dialog
      ref={ref}
      class={more}
      style={{ width: `${width}px` }}
      aria-labelledby={id}
      onCancel={(e) => {
        e.preventDefault()
        onClose()
      }}
      onClick={(e) => {
        if (e.target === ref.current) onClose()
      }}
    >
      <div class="dg">
        <h2 id={id}>{title}</h2>
        {children}
      </div>
    </dialog>
  )
}

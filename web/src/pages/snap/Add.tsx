import { useSignal } from '@preact/signals'
import { useEffect, useRef } from 'preact/hooks'
import { errorText } from '../../api/client'
import type { SnapAdded, SnapKind } from '../../api/wire/snap'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { toast } from '../../ui/toast'
import { canCapture, capture, upload } from './api'

type Props = { basket?: string; onAdded(added: SnapAdded): void }

const images = (files: FileList | null | undefined) =>
  [...(files ?? [])].filter((f) => f.type === 'image/png' || f.type === 'image/jpeg')

// The ways to add a picture: a capture of the screen, a file or the camera of a phone, and a paste.
export function Add({ basket, onAdded }: Props) {
  const busy = useSignal(false)
  const input = useRef<HTMLInputElement>(null)

  async function add(files: () => Promise<Blob[]>, kind: SnapKind) {
    if (busy.peek()) return
    busy.value = true
    try {
      let target = basket
      let added: SnapAdded | undefined
      // The pictures after the first one go to the same basket.
      for (const file of await files()) {
        added = await upload(file, kind, target)
        target = added.basket
      }
      if (added) {
        announce('The screenshot is in the basket.')
        onAdded(added)
      }
    } catch (err) {
      // A capture that the user ends is not a failure.
      if (!(err instanceof DOMException && err.name === 'NotAllowedError'))
        toast({ title: 'The picture is not added', body: errorText(err), state: 'fail' })
    } finally {
      busy.value = false
    }
  }

  const pasted = useRef(add)
  pasted.current = add
  useEffect(() => {
    const onPaste = (e: ClipboardEvent) => {
      const files = images(e.clipboardData?.files)
      if (!files.length) return
      e.preventDefault()
      void pasted.current(async () => files, 'paste')
    }
    addEventListener('paste', onPaste)
    return () => removeEventListener('paste', onPaste)
  }, [])

  return (
    <div class="f snap-add">
      {canCapture() && (
        <Button
          icon="camera"
          disabled={busy.value}
          onClick={() => void add(async () => [await capture()], 'window')}
        >
          Capture
        </Button>
      )}
      <Button icon="plus" disabled={busy.value} onClick={() => input.current?.click()}>
        Add a picture
      </Button>
      <input
        ref={input}
        type="file"
        class="sr"
        tabIndex={-1}
        aria-hidden="true"
        accept="image/png,image/jpeg"
        multiple
        onChange={(e) => {
          const files = images(e.currentTarget.files)
          e.currentTarget.value = ''
          void add(async () => files, 'paste')
        }}
      />
    </div>
  )
}

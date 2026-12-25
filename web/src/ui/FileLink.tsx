import { useState } from 'preact/hooks'
import { blobURL, homeFile } from '../api/blobs'
import { errorText } from '../api/client'
import { announce } from './announce'
import { toast } from './toast'

type Props = { name: string; url: string; class?: string }

// The name of a file. A file of the home is a button, because a link gets a refusal.
export function FileLink({ name, url, class: more }: Props) {
  const [busy, setBusy] = useState(false)
  const path = homeFile(url)
  if (!path)
    return (
      <a class={more} href={url} target="_blank" rel="noopener noreferrer">
        {name}
      </a>
    )

  async function save(path: string) {
    if (busy) return
    setBusy(true)
    announce(`Loading ${name}`)
    try {
      const a = document.createElement('a')
      a.href = await blobURL(path)
      a.download = name
      a.click()
      URL.revokeObjectURL(a.href)
    } catch (e) {
      toast({ title: `${name} did not download`, body: errorText(e), state: 'fail' })
    }
    setBusy(false)
  }

  return (
    <button
      type="button"
      class={more ? `file ${more}` : 'file'}
      aria-busy={busy}
      onClick={() => void save(path)}
    >
      {name}
    </button>
  )
}

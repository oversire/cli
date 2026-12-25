// The description of an intake item: the view, the editor and the files.
import { useEffect, useRef, useState } from 'preact/hooks'
import { pictures } from '../../api/blobs'
import { errorText } from '../../api/client'
import type { IntakeList, IntakeRow } from '../../api/wire/intake'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { Field } from '../../ui/Field'
import { FileLink } from '../../ui/FileLink'
import { Markdown } from '../../ui/Markdown'
import { Section } from '../../ui/Section'
import { Select } from '../../ui/Select'
import { TextArea } from '../../ui/TextArea'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { read, run } from './data'
import { FILE_LIMIT, PRIORITIES, sizeText } from './triage'

export function Description({ row }: { row: IntakeRow }) {
  if (row.body === undefined) return <p class="empty">Loading</p>
  if (!row.body.trim()) return <p class="m">No description.</p>
  return <Markdown text={row.body} image={pictures(row.images)} />
}

type Fields = { title: string; priority: string; body: string }
type Draft = Fields & { from: Fields } // from: the values at the start of the edit

const fieldsOf = (row: IntakeRow): Fields => ({
  title: row.title,
  priority: row.priority || 'none',
  body: row.body ?? '',
})

// The changed fields of an ItemPatch.
function patchOf({ from, ...now }: Draft) {
  return {
    ...(now.title !== from.title ? { title: now.title } : {}),
    ...(now.priority !== from.priority ? { priority: now.priority } : {}),
    ...(now.body !== from.body ? { bodyMarkdown: now.body } : {}),
  }
}

// The tracker can change while the user types. Then the user decides.
async function mayReplace(row: IntakeRow, from: Fields): Promise<boolean> {
  const list = await read<IntakeList>('intake.list', { project: row.project, id: row.id, detail: true })
  const item = list.items[0]
  if (!item || JSON.stringify(fieldsOf(item)) === JSON.stringify(from)) return true
  return ask({
    title: 'The item changed',
    body: `${row.tracker} has a newer text of this item. Your save replaces it.`,
    yes: 'Save my text',
  })
}

// The editor keeps a draft in the browser until the save or Cancel.
export function Editor({ row, onClose }: { row: IntakeRow; onClose(saved: boolean): void }) {
  const store = `oversire.intake-draft.${row.project}.${row.id}`
  const [draft, setDraft] = useState<Draft>(() => {
    const kept = localStorage.getItem(store)
    return kept ? (JSON.parse(kept) as Draft) : { ...fieldsOf(row), from: fieldsOf(row) }
  })
  const [busy, setBusy] = useState(false)
  const form = useRef<HTMLFormElement>(null)
  // The editor takes the focus, and gives it back to the control that opened it.
  useEffect(() => {
    const from = document.activeElement as HTMLElement | null
    form.current?.querySelector('input')?.focus()
    return () => from?.focus()
  }, [])
  const change = (patch: Partial<Fields>) => {
    const next = { ...draft, ...patch }
    localStorage.setItem(store, JSON.stringify(next))
    setDraft(next)
  }
  const close = (saved: boolean) => {
    localStorage.removeItem(store)
    onClose(saved)
  }

  const save = async () => {
    setBusy(true)
    try {
      if (!(await mayReplace(row, draft.from))) return
      const patch = patchOf(draft)
      if (Object.keys(patch).length === 0) return close(false)
      const done = await run({ id: 'intake.edit', args: { project: row.project, id: row.id, patch } })
      if (done) close(true)
    } catch (err) {
      toast({ title: errorText(err), state: 'fail' })
    } finally {
      setBusy(false)
    }
  }

  return (
    <form
      ref={form}
      class="intake-edit"
      onSubmit={(e) => {
        e.preventDefault()
        void save()
      }}
      onKeyDown={(e) => {
        if (e.key === 'Escape') onClose(false) // the draft stays
      }}
    >
      <Field label="Title">
        <TextInput required value={draft.title} onInput={(e) => change({ title: e.currentTarget.value })} />
      </Field>
      <Field label="Priority">
        <Select
          value={draft.priority}
          options={PRIORITIES.map((p) => ({ value: p, label: p }))}
          onChange={(e) => change({ priority: e.currentTarget.value })}
        />
      </Field>
      <Field label="Description" hint="Markdown">
        <TextArea rows={14} value={draft.body} onInput={(e) => change({ body: e.currentTarget.value })} />
      </Field>
      <div class="f end">
        <Button kind="ghost" onClick={() => close(false)}>
          Cancel
        </Button>
        <Button kind="main" type="submit" disabled={busy}>
          Save
        </Button>
      </div>
    </form>
  )
}

const base64 = (file: File): Promise<string> =>
  new Promise((ok, fail) => {
    const reader = new FileReader()
    reader.onload = () => ok(String(reader.result).replace(/^data:[^,]*,/, ''))
    reader.onerror = () => fail(new Error(`${file.name} does not load.`))
    reader.readAsDataURL(file)
  })

async function attach(row: IntakeRow, files: File[]): Promise<void> {
  for (const file of files) {
    if (file.size > FILE_LIMIT) {
      toast({ title: `${file.name} is larger than 10 MB.`, state: 'fail' })
      continue
    }
    const done = await run({
      id: 'item.attach',
      args: {
        key: row.key ?? row.id,
        project: row.project,
        id: row.workItemId,
        ...(row.url ? { url: row.url } : {}),
        name: file.name,
        mimeType: file.type || 'application/octet-stream',
        data: await base64(file),
      },
    })
    if (done) toast({ title: done.summary, state: 'pass' })
  }
}

type FilesProps = { row: IntakeRow; writable: boolean; onAttached(): void }

export function Files({ row, writable, onAttached }: FilesProps) {
  const input = useRef<HTMLInputElement>(null)
  const files = row.attachments ?? []
  const add = useRef<(list: File[]) => void>(() => {})
  add.current = (list) => void attach(row, list).then(onAttached)

  // A paste of a picture or a file outside a field attaches it.
  useEffect(() => {
    if (!writable) return
    const paste = (e: ClipboardEvent) => {
      const list = [...(e.clipboardData?.files ?? [])]
      if (!list.length || (e.target as Element).closest?.('input, textarea, dialog')) return
      e.preventDefault()
      add.current(list)
    }
    document.addEventListener('paste', paste)
    return () => document.removeEventListener('paste', paste)
  }, [writable])

  if (!files.length && !writable) return null
  return (
    <Section
      title="Files"
      end={
        writable && (
          <>
            <Button small kind="ghost" onClick={() => input.current?.click()}>
              Attach
            </Button>
            <input
              ref={input}
              type="file"
              multiple
              hidden
              onChange={(e) => {
                add.current([...(e.currentTarget.files ?? [])])
                e.currentTarget.value = ''
              }}
            />
          </>
        )
      }
    >
      {files.length === 0 ? (
        <p class="s m">Attach a file, or paste one. The limit is 10 MB each.</p>
      ) : (
        <ul class="rows" aria-label="Files">
          {files.map((f) => (
            <li class="row" key={f.id}>
              {f.url ? (
                <FileLink class="lk cut" name={f.name} url={f.url} />
              ) : (
                <span class="cut">{f.name}</span>
              )}
              <span class="grow" />
              <span class="s m">{sizeText(f.size)}</span>
            </li>
          ))}
        </ul>
      )}
    </Section>
  )
}

import { useEffect, useRef, useState } from 'preact/hooks'
import { type BatchCall, batch, get } from '../../api/client'
import { useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { ItemDraft } from '../../api/wire/work'
import { setQuery } from '../../shell/router'
import { Button } from '../../ui/Button'
import { Chips } from '../../ui/Chips'
import { Dialog } from '../../ui/Dialog'
import { Field } from '../../ui/Field'
import { Select } from '../../ui/Select'
import { TextArea } from '../../ui/TextArea'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { io } from './ItemMenu'
import { epicList, type Label, labels, type Person, people, projectList } from './reads'
import { write } from './state'
import './work-kit.css'

// The values of the URL of the dialog. `text` is the id of a handoff text of the shim.
export type NewItemValues = { project?: string; title?: string; goal?: string; text?: string }

type Draft = {
  title: string
  goal: string
  project: string
  priority: string
  labels: string[]
  assignee: string
  epic: string
  parent: string
}

type Choices = { labels: Label[]; people: Person[]; epics: { id: string; title: string }[] }

const NONE: Choices = { labels: [], people: [], epics: [] }

const PRIORITIES = ['Urgent', 'High', 'Medium', 'Low']

const option = (value: string, label = value) => ({ value, label })

// The labels, people and epics of a project. A list that does not load stays empty.
function useChoices(project: string): Choices {
  const [choices, setChoices] = useState(NONE)
  useEffect(() => {
    setChoices(NONE)
    if (!project) return
    let current = true
    void Promise.all([
      labels(project).catch(() => []),
      people(project).catch(() => []),
      epicList({ project }).catch(() => []),
    ]).then(([l, p, e]) => current && setChoices({ labels: l, people: p, epics: e }))
    return () => {
      current = false
    }
  }, [project])
  return choices
}

export async function base64(file: File): Promise<string> {
  const url = await new Promise<string>((done, fail) => {
    const reader = new FileReader()
    reader.onload = () => done(String(reader.result))
    reader.onerror = () => fail(new Error(`${file.name} did not load.`))
    reader.readAsDataURL(file)
  })
  return url.slice(url.indexOf(',') + 1)
}

// A call body has at most 16 MB, and base64 makes the files a third larger.
const BATCH_FILES = 11 << 20

// Makes the item, assigns it and adds its files in one call. A step that fails shows its text.
async function create(d: Draft, files: File[]): Promise<string | undefined> {
  const calls: BatchCall[] = [
    {
      as: 'item',
      action: 'item.create',
      args: {
        project: d.project,
        title: d.title.trim(),
        body: d.goal,
        ...(d.priority && { priority: d.priority }),
        ...(d.labels.length && { labels: d.labels }),
        ...(d.epic && { epic: d.epic }),
        ...(d.parent.trim() && { parent: d.parent.trim() }),
      },
    },
  ]
  if (d.assignee) calls.push({ action: 'item.assign', args: { key: '@item', people: [d.assignee] } })
  const attach = async (key: string, file: File) => ({
    key,
    project: d.project,
    name: file.name,
    mimeType: file.type,
    data: await base64(file),
  })
  const together = files.reduce((n, f) => n + f.size, 0) <= BATCH_FILES
  if (together) {
    for (const file of files) calls.push({ action: 'item.attach', args: await attach('@item', file) })
  }
  const r = await batch(calls)
  if (r.status !== 'ok') toast({ title: r.summary, state: 'fail' })
  const made = (r.data as { results?: { status: string; key: string; note?: string }[] })?.results?.[0]
  if (made?.status !== 'ok') return undefined
  if (!together) {
    for (const file of files) await write(io, 'item.attach', await attach(made.key, file))
  }
  toast({ title: [`${made.key} is made.`, made.note].filter(Boolean).join(' ') })
  return made.key
}

// The text of the shim is read one time. It is never in a URL.
function useHandoff(id: string | undefined, fill: (text: string) => void): void {
  useEffect(() => {
    if (!id) return
    setQuery({ text: undefined })
    // A text that is gone leaves the dialog empty.
    void get<{ text: string }>(`/v1/handoff/${encodeURIComponent(id)}`).then(
      (r) => fill(r.text),
      () => {},
    )
  }, [])
}

type Props = { initial: NewItemValues; onClose(): void; made(key: string): void }

export function NewItem({ initial, onClose, made }: Props) {
  const [d, setDraft] = useState<Draft>({
    title: initial.title ?? '',
    goal: initial.goal ?? '',
    project: initial.project?.toUpperCase() ?? '',
    priority: '',
    labels: [],
    assignee: '',
    epic: '',
    parent: '',
  })
  const set = (patch: Partial<Draft>) => setDraft((old) => ({ ...old, ...patch }))
  const [files, setFiles] = useState<File[]>([])
  const [before, setBefore] = useState<string>() // the goal before Tidy
  const [busy, setBusy] = useState(false)
  const title = useRef<HTMLDivElement>(null)
  const projects = useResource('project.list', projectList, ['state/feed'])
  const choices = useChoices(d.project)
  useHandoff(initial.text, (goal) => set({ goal }))
  useEffect(() => title.current?.querySelector('input')?.focus(), [])

  const addFiles = (list: Iterable<File>) => setFiles((old) => [...old, ...list])

  const ai = async (mode: 'draft' | 'tidy') => {
    setBusy(true)
    const project = d.project ? { project: d.project } : {}
    const r = await write(io, 'item.draft', { mode, title: d.title, body: d.goal, ...project })
    setBusy(false)
    if (!r) return
    const out = r.data as ItemDraft
    if (mode === 'tidy') {
      setBefore(d.goal)
      set({ goal: out.body ?? d.goal })
    } else {
      set({
        title: out.title ?? d.title,
        project: out.project ?? d.project,
        priority: out.fields?.Priority ?? d.priority,
      })
    }
  }

  const submit = async () => {
    if (busy || !canWrite.value || !d.title.trim() || !d.project) return
    setBusy(true)
    const key = await create(d, files).catch((err: Error) => {
      toast({ title: err.message, state: 'fail' })
      return undefined
    })
    setBusy(false)
    if (key) made(key)
  }

  return (
    <Dialog title="New item" width={640} onClose={onClose}>
      <form
        class="dg-form"
        onSubmit={(e) => {
          e.preventDefault()
          void submit()
        }}
        onKeyDown={(e) => {
          if (e.key !== 'Enter' || !(e.metaKey || e.ctrlKey)) return
          e.preventDefault()
          void submit()
        }}
      >
        <div ref={title}>
          <Field label="Title">
            <TextInput value={d.title} required onInput={(e) => set({ title: e.currentTarget.value })} />
          </Field>
        </div>
        <Field label="Goal" hint="Markdown. You can paste an image.">
          <TextArea
            rows={8}
            value={d.goal}
            onInput={(e) => set({ goal: e.currentTarget.value })}
            onPaste={(e) => {
              const pasted = [...(e.clipboardData?.files ?? [])]
              if (!pasted.length) return
              e.preventDefault()
              addFiles(pasted)
            }}
          />
        </Field>
        <div class="f">
          <Button small disabled={busy || !(d.title || d.goal)} onClick={() => void ai('draft')}>
            Draft
          </Button>
          <Button small disabled={busy || !d.goal} onClick={() => void ai('tidy')}>
            Tidy
          </Button>
          {before !== undefined && (
            <Button
              small
              kind="ghost"
              onClick={() => {
                set({ goal: before })
                setBefore(undefined)
              }}
            >
              Undo
            </Button>
          )}
        </div>
        <Fields d={d} set={set} choices={choices} projects={projects.data.value?.projects ?? []} />
        <Field label="Files">
          <input type="file" multiple onChange={(e) => addFiles(e.currentTarget.files ?? [])} />
        </Field>
        {files.length > 0 && <p class="s m">{files.map((f) => f.name).join(', ')}</p>}
        <div class="f end">
          <Button kind="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button
            type="submit"
            kind="main"
            disabled={busy || !canWrite.value || !d.title.trim() || !d.project}
          >
            Create item
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

type FieldsProps = {
  d: Draft
  set(patch: Partial<Draft>): void
  choices: Choices
  projects: { identifier: string; name: string }[]
}

function Fields({ d, set, choices, projects }: FieldsProps) {
  return (
    <>
      <Field label="Project">
        <Select
          value={d.project}
          required
          onChange={(e) => set({ project: e.currentTarget.value, labels: [], assignee: '', epic: '' })}
          options={[
            option('', 'Select a project'),
            ...projects.map((p) => option(p.identifier, `${p.identifier}: ${p.name}`)),
          ]}
        />
      </Field>
      <Field label="Priority">
        <Select
          value={d.priority}
          onChange={(e) => set({ priority: e.currentTarget.value })}
          options={[option('', 'No priority'), ...PRIORITIES.map((p) => option(p))]}
        />
      </Field>
      {choices.labels.length > 0 && (
        <div class="fld">
          {/* The legend of Chips gives the name. This line shows it. */}
          <span class="s" aria-hidden="true">
            Labels
          </span>
          <Chips
            label="Labels"
            value={d.labels}
            onChange={(list) => set({ labels: list })}
            options={choices.labels.map((l) => option(l.name))}
          />
        </div>
      )}
      <Field label="Assignee">
        <Select
          value={d.assignee}
          onChange={(e) => set({ assignee: e.currentTarget.value })}
          options={[option('', 'No assignee'), ...choices.people.map((p) => option(p.id, p.name))]}
        />
      </Field>
      <Field label="Epic">
        <Select
          value={d.epic}
          onChange={(e) => set({ epic: e.currentTarget.value })}
          options={[option('', 'No epic'), ...choices.epics.map((e) => option(e.id, e.title))]}
        />
      </Field>
      <Field label="Parent item" hint="The key of the item, for example CAR-12.">
        <TextInput value={d.parent} onInput={(e) => set({ parent: e.currentTarget.value })} />
      </Field>
    </>
  )
}

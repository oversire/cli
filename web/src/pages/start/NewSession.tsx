import { useEffect, useId, useRef, useState } from 'preact/hooks'
import { errorText, send } from '../../api/client'
import { useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type {
  SessionMachine,
  SessionOptions,
  SessionProject,
  WorkspaceFilesResult,
} from '../../api/wire/daemon'
import type { ItemView } from '../../api/wire/work'
import type { RouteProps } from '../../shell/registry'
import { back, navigate } from '../../shell/router'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { Checkbox } from '../../ui/Checkbox'
import { Dialog } from '../../ui/Dialog'
import { Field } from '../../ui/Field'
import { IconButton } from '../../ui/IconButton'
import { Loaded } from '../../ui/Loaded'
import { PageHead } from '../../ui/PageHead'
import { Select } from '../../ui/Select'
import { TextArea } from '../../ui/TextArea'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { act, base64, read } from './calls'
import {
  addFiles,
  blocker,
  intakeBlocker,
  itemBlocker,
  itemKey,
  pasteName,
  projectOf,
  titleOf,
} from './newSessionModel'
import './start.css'

// What the browser keeps between visits.
type Draft = { project?: string; title?: string; prompt?: string; intake?: boolean }

const STORE = 'oversire.newSession'

function stored(): Draft {
  try {
    return JSON.parse(localStorage.getItem(STORE) ?? '{}') as Draft
  } catch {
    return {}
  }
}

function keep(d: Draft): void {
  localStorage.setItem(STORE, JSON.stringify(d))
}

export const useOptions = () =>
  useResource('start.options', (signal) => read<SessionOptions>('session.options', {}, signal), [
    'state/store',
  ])

// The URL only fills the fields. The user starts the session.
export function NewSession({ query }: RouteProps) {
  const options = useOptions()
  return (
    <div class="pg">
      <PageHead title="New session" />
      <Dialog title="New session" onClose={back} width={600}>
        <Loaded of={options}>{(o) => <Form options={o} query={query} />}</Loaded>
      </Dialog>
    </div>
  )
}

type Fields = { project: string; title: string; prompt: string; intake: boolean }

// The fields of the dialog. The browser keeps them, but no text of a URL with an item: it is a different start.
function useFields(options: SessionOptions, query: URLSearchParams, item: string) {
  const [fields, setFields] = useState<Fields>(() => {
    const old: Draft = item ? { ...stored(), title: '', prompt: '' } : stored()
    return {
      project: query.get('project') ?? old.project ?? options.projects[0]?.key ?? '',
      title: old.title ?? '',
      prompt: query.get('prompt') ?? old.prompt ?? '',
      intake: old.intake ?? options.intake,
    }
  })
  const set = (patch: Partial<Fields>) => {
    const next = { ...fields, ...patch }
    setFields(next)
    keep(item ? { ...stored(), project: next.project, intake: next.intake } : next)
  }
  return [fields, set] as const
}

// The work of a button. Its error shows in the dialog.
function useSubmit() {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()
  const submit = async (work: () => Promise<void>) => {
    setBusy(true)
    setError(undefined)
    try {
      await work()
    } catch (err) {
      setError(errorText(err))
    }
    setBusy(false)
  }
  return { busy, error, submit }
}

// A pasted image gets the name pasted-N.png.
function pasted(data: DataTransfer | null, old: File[]): File[] {
  const names = old.map((f) => f.name)
  return [...(data?.files ?? [])].map((f) => {
    if (!f.type.startsWith('image/')) return f
    const name = pasteName(names)
    names.push(name)
    return new File([f], name, { type: f.type })
  })
}

async function call(id: string, args: object) {
  const r = await act(id, args)
  if (r.status !== 'ok') throw new Error(r.summary)
  return r
}

// Forgets the texts of the kept draft, and tells what the daemon did.
function sent(summary: string): void {
  keep({ ...stored(), prompt: '', title: '' })
  toast({ title: summary, state: 'pass' })
}

async function open(id: 'session.start' | 'session.new', args: object): Promise<void> {
  const r = await call(id, args)
  sent(r.summary)
  const made = r.data as { pane?: string; session: { id: string } }
  navigate(`session/${encodeURIComponent(made.pane || made.session.id)}`, { replace: true })
}

const ownAgent = (agent: string, project: SessionProject | undefined) =>
  agent && agent !== project?.agent ? { agent } : {}

// The prompt of a URL with an item is a note for the agent.
function startItem(key: string, project: SessionProject | undefined, agent: string, prompt: string) {
  const note = itemKey(prompt) ? '' : prompt.trim()
  return open('session.start', { key, ...ownAgent(agent, project), ...(note && { note }) })
}

async function startNew(
  project: string | undefined,
  d: Fields,
  files: File[],
  machine: string,
  own: { agent?: string },
) {
  const fields = { project, prompt: d.prompt, title: d.title, intake: d.intake }
  return open('session.new', { ...fields, machine, files: await upload(files), ...own })
}

async function upload(files: File[]): Promise<string[]> {
  const paths: string[] = []
  // One call for each file keeps equal names apart.
  for (const f of files) {
    const body = { files: [{ name: f.name, data: await base64(f) }] }
    paths.push(...(await send<WorkspaceFilesResult>('POST', '/v1/files', body)).paths)
  }
  return paths
}

async function createIntake(project: string, d: Fields, files: File[]): Promise<void> {
  const r = await call('intake.create', {
    project,
    title: d.title.trim() || titleOf(d.prompt),
    body: d.prompt,
  })
  const made = r.data as { key: string; id: string; url: string }
  const lost: string[] = []
  for (const f of files) {
    const to = { key: made.key, project, id: made.id, url: made.url }
    const file = { name: f.name, mimeType: f.type, data: await base64(f) }
    await call('item.attach', { ...to, ...file }).catch(() => lost.push(f.name))
  }
  sent(r.summary)
  if (lost.length)
    toast({ title: `These files did not upload to ${made.key}: ${lost.join(', ')}.`, state: 'fail' })
  back()
}

// Cmd or Ctrl with Enter starts the session. Enter alone makes a new line.
function submitOnEnter(e: KeyboardEvent) {
  if (e.key === 'Enter' && (e.metaKey || e.ctrlKey))
    (e.currentTarget as HTMLTextAreaElement).form?.requestSubmit()
}

function Form({ options, query }: { options: SessionOptions; query: URLSearchParams }) {
  const [item, setItem] = useState(() => itemKey(query.get('item') ?? ''))
  const [d, set] = useFields(options, query, item)
  const [agent, setAgent] = useState('')
  const [machine, setMachine] = useState(options.machine)
  const [files, setFiles] = useState<File[]>([])
  const { busy, error, submit } = useSubmit()
  const prompt = useRef<HTMLDivElement>(null)
  // The fields come after the dialog opens, so the dialog cannot choose the focus.
  useEffect(() => prompt.current?.querySelector('textarea')?.focus(), [])

  const key = item || itemKey(d.prompt)
  const project = projectOf(options.projects, key ? key.slice(0, key.lastIndexOf('-')) : d.project)
  const form = { project, prompt: d.prompt, files, intake: d.intake }
  const stop = key ? itemBlocker(project) : blocker(options, form)
  const off = !canWrite.value || busy

  const add = (more: File[]) => {
    const next = addFiles(files, more)
    setFiles(next)
    announce(`${next.length} ${next.length === 1 ? 'file' : 'files'} attached.`)
  }

  const start = () => {
    if (key) return startItem(key, project, agent, item ? d.prompt : '')
    return startNew(project?.key, d, files, machine, ownAgent(agent, project))
  }

  return (
    <form
      class="start-form"
      onPaste={(e) => {
        const more = pasted(e.clipboardData, files)
        if (!more.length) return
        e.preventDefault()
        add(more)
      }}
      onDragOver={(e) => e.preventDefault()}
      onDrop={(e) => {
        e.preventDefault()
        add([...(e.dataTransfer?.files ?? [])])
      }}
      onSubmit={(e) => {
        e.preventDefault()
        if (!off && !stop) void submit(start)
      }}
    >
      {!canWrite.value && <p class="note">This browser can only read and answer.</p>}
      {key ? (
        <ItemCard key={key} id={key} onRemove={item ? () => setItem('') : undefined} />
      ) : (
        <ProjectFields options={options} fields={d} set={set} />
      )}
      <div ref={prompt}>
        <Field label="What must the agent do?">
          <TextArea
            rows={5}
            value={d.prompt}
            onInput={(e) => set({ prompt: e.currentTarget.value })}
            onKeyDown={submitOnEnter}
          />
        </Field>
      </div>
      {!key && <Files files={files} add={add} remove={(f) => setFiles(files.filter((o) => o !== f))} />}
      {!key && project && (
        <Checkbox
          label={`Also create an intake item in ${project.key}`}
          checked={d.intake}
          onChange={(intake) => set({ intake })}
        />
      )}
      <div class="start-two">
        <AgentField agents={options.agents} project={project} value={agent} onChange={setAgent} />
        {!key && <MachineField machines={options.machines} value={machine} onChange={setMachine} />}
      </div>
      {project?.folder && <p class="s m start-path">Folder: {project.folder}</p>}
      <Notes stop={stop} error={error} />
      <Buttons
        off={off}
        busy={busy}
        stop={stop}
        intake={!key && d.intake ? intakeBlocker(options, form) : null}
        onIntake={() => void submit(() => createIntake(project?.key ?? '', d, files))}
      />
    </form>
  )
}

type AgentProps = {
  agents: string[]
  project: SessionProject | undefined
  value: string // "": the agent of the project
  onChange(agent: string): void
}

function AgentField({ agents, project, value, onChange }: AgentProps) {
  const label = (a: string) => (a === project?.agent ? `${a} (agent of ${project.key})` : a)
  return (
    <Field label="Agent">
      <Select
        value={value || project?.agent || ''}
        options={agents.map((a) => ({ value: a, label: label(a) }))}
        onChange={(e) => onChange(e.currentTarget.value)}
      />
    </Field>
  )
}

type MachineProps = { machines: SessionMachine[]; value: string; onChange(machine: string): void }

function MachineField({ machines, value, onChange }: MachineProps) {
  const label = (m: SessionMachine) => (m.online ? m.name : `${m.name} (offline)`)
  return (
    <Field label="Machine">
      <Select
        value={value}
        options={machines.map((m) => ({ value: m.id, label: label(m) }))}
        onChange={(e) => onChange(e.currentTarget.value)}
      />
    </Field>
  )
}

function Notes({ stop, error }: { stop: string | undefined; error: string | undefined }) {
  return (
    <>
      {stop && (
        <p class="s" role="status">
          {stop}
        </p>
      )}
      {error && (
        <p class="note" role="alert">
          {error}
        </p>
      )}
    </>
  )
}

type ButtonsProps = {
  off: boolean
  busy: boolean
  stop: string | undefined
  intake: string | null | undefined // why "Create intake" cannot run; null: no button
  onIntake(): void
}

function Buttons({ off, busy, stop, intake, onIntake }: ButtonsProps) {
  return (
    <div class="f end start-buttons">
      <Button kind="ghost" onClick={back}>
        Cancel
      </Button>
      {intake !== null && (
        <Button disabled={off || intake !== undefined} onClick={onIntake}>
          Create intake
        </Button>
      )}
      <Button type="submit" kind="main" disabled={off || stop !== undefined}>
        {busy ? 'Starting…' : 'Start session'}
      </Button>
    </div>
  )
}

type ProjectProps = { options: SessionOptions; fields: Fields; set(patch: Partial<Fields>): void }

// The project, with a search, and the title of an intake item.
function ProjectFields({ options, fields, set }: ProjectProps) {
  const list = useId()
  return (
    <>
      <Field label="Project">
        <TextInput
          type="search"
          list={list}
          value={fields.project}
          onInput={(e) => set({ project: e.currentTarget.value })}
        />
      </Field>
      <datalist id={list}>
        {options.projects.map((p) => (
          <option key={p.key} value={p.key}>
            {p.name}
          </option>
        ))}
      </datalist>
      <Field label="Title" hint="The title of the intake item. Empty: the first line of the prompt.">
        <TextInput value={fields.title} onInput={(e) => set({ title: e.currentTarget.value })} />
      </Field>
    </>
  )
}

type FilesProps = { files: File[]; add(more: File[]): void; remove(f: File): void }

function Files({ files, add, remove }: FilesProps) {
  const picker = useRef<HTMLInputElement>(null)
  return (
    <>
      <div class="f start-files">
        <Button small icon="plus" onClick={() => picker.current?.click()}>
          Choose files
        </Button>
        <span class="s m">or paste or drop them here</span>
        <input
          ref={picker}
          type="file"
          multiple
          hidden
          onChange={(e) => {
            add([...(e.currentTarget.files ?? [])])
            e.currentTarget.value = ''
          }}
        />
      </div>
      {files.length > 0 && (
        <ul class="start-list" aria-label="Files">
          {files.map((f) => (
            <li key={`${f.name}:${f.size}`} class="f">
              <span class="grow cut">{f.name}</span>
              <span class="s m">{Math.max(1, Math.round(f.size / 1024))} KB</span>
              <IconButton small icon="x" label={`Remove ${f.name}`} onClick={() => remove(f)} />
            </li>
          ))}
        </ul>
      )}
    </>
  )
}

function ItemCard({ id, onRemove }: { id: string; onRemove: (() => void) | undefined }) {
  const of = useResource(`start.item:${id}`, (signal) => read<ItemView>('item.get', { key: id }, signal), [
    'state/store',
  ])
  return (
    <div class="note">
      <span class="k">{id}</span>
      <span class="grow">{of.data.value?.title ?? of.error.value?.message ?? 'Loading'}</span>
      {onRemove && <IconButton small icon="x" label={`Do not use ${id}`} onClick={onRemove} />}
    </div>
  )
}

import { useLayoutEffect, useRef, useState } from 'preact/hooks'
import { get } from '../../../api/client'
import { useResource } from '../../../api/resource'
import { canWrite } from '../../../api/session'
import type { AppCallResult } from '../../../api/wire/app-call'
import type { MemoryEntry, ProjectMemory } from '../../../api/wire/memory'
import { ask } from '../../../ui/ask'
import { Button } from '../../../ui/Button'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { run, useProjectRead } from './data'
import { counter } from './model'
import { CanWrite, type SectionProps } from './parts'

type EditorProps = {
  label: string
  saved: string
  lines: number
  placeholder: string
  save(text: string): Promise<boolean>
  cancel?: () => void
}

// A text with a limit. Command-S saves and Esc reverts.
function Editor({ label, saved, lines, placeholder, save, cancel }: EditorProps) {
  const [draft, setDraft] = useState<string>()
  const text = draft ?? saved
  const count = counter(text)
  const changed = text !== saved && text.trim() !== '' && !count.over
  const submit = async () => {
    if (changed && (await save(text.trim()))) setDraft(undefined)
  }
  const revert = () => {
    setDraft(undefined)
    cancel?.()
  }
  const field = useRef<HTMLTextAreaElement>(null)
  // The editor of a fact opens from a button: the focus goes to the text.
  const opened = cancel !== undefined
  useLayoutEffect(() => {
    if (opened) field.current?.focus()
  }, [opened])
  return (
    <form
      class="pset-edit"
      onSubmit={(e) => {
        e.preventDefault()
        void submit()
      }}
      onKeyDown={(e) => {
        if (e.key === 's' && (e.metaKey || e.ctrlKey)) {
          e.preventDefault()
          void submit()
        } else if (e.key === 'Escape') revert()
      }}
    >
      <textarea
        ref={field}
        class="ta"
        aria-label={label}
        rows={lines}
        placeholder={placeholder}
        readOnly={!canWrite.value}
        value={text}
        onInput={(e) => setDraft(e.currentTarget.value)}
      />
      <div class="f pset-wrap">
        <span class={count.over ? 's f' : 's m'} role={count.over ? 'alert' : undefined}>
          {count.text}
        </span>
        <span class="grow" />
        <CanWrite>
          <Button small kind="ghost" disabled={!cancel && draft === undefined} onClick={revert}>
            {cancel ? 'Cancel' : 'Revert'}
          </Button>
          <Button small kind="main" type="submit" disabled={!changed}>
            Save
          </Button>
        </CanWrite>
      </div>
    </form>
  )
}

const who = (f: MemoryEntry) =>
  `${f.source === 'user' ? 'You' : 'AI, accepted'}, ${new Date(f.updatedAt).toLocaleDateString()}`

export function Memory({ project, row }: SectionProps) {
  // A project with no north star gives an answer with no data.
  const star = useResource(
    `pset-star:${project}`,
    async (signal) => {
      const r = await get<AppCallResult>('/v1/actions/project.northStar', {
        query: { args: JSON.stringify({ project }) },
        signal,
      })
      return { text: (r.data as { text?: string } | undefined)?.text ?? '' }
    },
    { store: true, mirror: true },
  )
  const facts = useProjectRead<ProjectMemory>('project.memory', project)
  const [editing, setEditing] = useState<string>() // a fact id, or "" for a new fact
  // The focus goes back to the button that opened an editor.
  const opener = useRef<string | undefined>(undefined)
  useLayoutEffect(() => {
    if (editing !== undefined) opener.current = editing
    else if (opener.current !== undefined) {
      document.querySelector<HTMLElement>(`[data-fid="fact:${opener.current}"]`)?.focus()
      opener.current = undefined
    }
  }, [editing])
  const write = async (id: string, args: object, of: { reload(): Promise<void> }) => {
    const done = await run(id, { project, ...args })
    if (done) await of.reload()
    return done
  }
  const saveFact = async (text: string, id?: string) => {
    const done = await write('project.setMemory', id ? { id, text } : { text }, facts)
    if (done) setEditing(undefined)
    return done
  }
  const remove = async (f: MemoryEntry) => {
    if (!(await ask({ title: 'Delete the entry', body: f.text, yes: 'Delete', risk: true }))) return
    await write('project.removeMemory', { id: f.id }, facts)
  }
  return (
    <>
      <Section title="North star">
        <p class="s m">
          The true north of {row?.name ?? project}. Triage and the queue order read it. Keep it short.
        </p>
        <Loaded of={star}>
          {({ text }) => (
            <Editor
              label="North star"
              saved={text}
              lines={5}
              placeholder="What this project is for, and what is out of scope."
              save={(t) => write('project.setNorthStar', { text: t }, star)}
            />
          )}
        </Loaded>
      </Section>
      <Section
        title="Project memory"
        end={
          <CanWrite>
            <Button small icon="plus" data-fid="fact:" onClick={() => setEditing('')}>
              Add entry
            </Button>
          </CanWrite>
        }
      >
        <p class="s m">Short facts that AI jobs read. An accepted AI suggestion adds one here.</p>
        <Loaded of={facts}>
          {(m) => (
            <ul class="pset-list" aria-label="Project memory">
              {m.facts.map((f) =>
                editing === f.id ? (
                  <li key={f.id}>
                    <Editor
                      label="Memory entry"
                      saved={f.text}
                      lines={2}
                      placeholder="A short fact"
                      save={(t) => saveFact(t, f.id)}
                      cancel={() => setEditing(undefined)}
                    />
                  </li>
                ) : (
                  <li key={f.id} class="f pset-wrap">
                    <span class="grow">{f.text}</span>
                    <span class="s m">{who(f)}</span>
                    <CanWrite>
                      <Button
                        small
                        data-fid={`fact:${f.id}`}
                        aria-label={`Edit entry: ${f.text}`}
                        onClick={() => setEditing(f.id)}
                      >
                        Edit
                      </Button>
                      <Button
                        small
                        kind="risk"
                        aria-label={`Delete entry: ${f.text}`}
                        onClick={() => void remove(f)}
                      >
                        Delete
                      </Button>
                    </CanWrite>
                  </li>
                ),
              )}
              {editing === '' && (
                <li key="new">
                  <Editor
                    label="New memory entry"
                    saved=""
                    lines={2}
                    placeholder="For example: the app never stores GitHub tokens."
                    save={(t) => saveFact(t)}
                    cancel={() => setEditing(undefined)}
                  />
                </li>
              )}
              {!m.facts.length && editing !== '' && <li class="s m">No entries</li>}
            </ul>
          )}
        </Loaded>
      </Section>
    </>
  )
}

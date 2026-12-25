// The words of an item: the description with its editor, and the comments.
import { useEffect, useRef, useState } from 'preact/hooks'
import { pictures } from '../../api/blobs'
import { canWrite } from '../../api/session'
import type { ItemDraft, ItemView } from '../../api/wire/work'
import { Avatar } from '../../ui/Avatar'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { Markdown } from '../../ui/Markdown'
import { Section } from '../../ui/Section'
import { TextArea } from '../../ui/TextArea'
import { toast } from '../../ui/toast'
import { io } from '../work-kit/ItemMenu'
import { age } from '../work-kit/item'
import { base64 } from '../work-kit/NewItem'
import { itemView } from '../work-kit/reads'
import { write } from '../work-kit/state'
import { run } from './data'

type Props = { item: ItemView; changed(): void }

const draftKey = (key: string) => `oversire.draft.body.${key}`

const fail = (err: unknown) =>
  toast({ title: err instanceof Error ? err.message : String(err), state: 'fail' })

// Saves the description. A save that fails can still reach the tracker, so the page reads again and tells it.
async function save(key: string, body: string): Promise<boolean> {
  const r = await io.act('item.edit', { key, body }).catch(() => undefined)
  if (r?.status === 'ok') return true
  const now = await itemView(key).catch(() => undefined)
  const there = (now?.body ?? '').trim() === body.trim()
  const what = there ? 'The tracker has the text.' : 'The tracker does not have the text. The draft stays.'
  toast({ title: r?.summary ?? 'The save did not answer.', body: what, state: there ? 'warn' : 'fail' })
  return there
}

async function attach(key: string, file: File, changed: () => void): Promise<void> {
  try {
    const data = await base64(file)
    await run('item.attach', { key, name: file.name, mimeType: file.type, data }, changed)
  } catch (err) {
    fail(err)
  }
}

function Editor({ item, changed, start, onClose }: Props & { start: string; onClose(): void }) {
  const [text, setText] = useState(start)
  const [before, setBefore] = useState<string>() // the text before Tidy
  const [busy, setBusy] = useState(false)
  const form = useRef<HTMLFormElement>(null)
  const { key } = item
  useEffect(() => form.current?.querySelector('textarea')?.focus(), [])
  const change = (value: string) => {
    setText(value)
    localStorage.setItem(draftKey(key), value)
  }
  const end = () => {
    localStorage.removeItem(draftKey(key))
    onClose()
  }
  const submit = async () => {
    setBusy(true)
    const saved = await save(key, text)
    setBusy(false)
    if (!saved) return
    announce('The description is saved')
    changed()
    end()
  }
  const tidy = async () => {
    setBusy(true)
    const r = await write(io, 'item.draft', {
      mode: 'tidy',
      title: item.title,
      body: text,
      project: item.project,
    })
    setBusy(false)
    if (!r) return
    setBefore(text)
    change((r.data as ItemDraft).body ?? text)
  }
  return (
    <form
      ref={form}
      class="it-form"
      onSubmit={(e) => {
        e.preventDefault()
        void submit()
      }}
    >
      <TextArea
        aria-label="Description, Markdown"
        rows={16}
        value={text}
        onInput={(e) => change(e.currentTarget.value)}
      />
      <div class="f it-wrap">
        <Button type="submit" kind="main" disabled={busy}>
          Save
        </Button>
        <Button kind="ghost" onClick={end}>
          Cancel
        </Button>
        <Button disabled={busy || !text} onClick={() => void tidy()}>
          Tidy
        </Button>
        {before !== undefined && (
          <Button
            kind="ghost"
            onClick={() => {
              change(before)
              setBefore(undefined)
            }}
          >
            Undo Tidy
          </Button>
        )}
      </div>
    </form>
  )
}

export function Description({ item, changed }: Props) {
  const [editing, setEditing] = useState<string>()
  const draft = localStorage.getItem(draftKey(item.key))
  const body = item.body ?? ''
  const unsaved = draft !== null && draft !== body
  return (
    <Section
      title="Description"
      end={
        canWrite.value &&
        editing === undefined && (
          <>
            <label class="btn sm ghost it-file">
              Attach a file
              <input
                type="file"
                class="sr"
                onChange={(e) => {
                  for (const file of e.currentTarget.files ?? []) void attach(item.key, file, changed)
                  e.currentTarget.value = ''
                }}
              />
            </label>
            <Button small data-fid="edit" onClick={() => setEditing(unsaved ? draft : body)}>
              {unsaved ? 'Continue the draft' : 'Edit'}
            </Button>
          </>
        )
      }
    >
      {editing !== undefined ? (
        <Editor item={item} changed={changed} start={editing} onClose={() => setEditing(undefined)} />
      ) : (
        <>
          {unsaved && <p class="s m">A draft of this text is not saved.</p>}
          {body ? <Markdown text={body} image={pictures(item.images)} /> : <p class="s m">No description.</p>}
          {item.cut && <p class="s m">{item.cut}</p>}
        </>
      )}
    </Section>
  )
}

// A comment that did not go out stays for each view of the item.
const unsent = new Map<string, string>()

export function CommentBox({ itemKey, sent }: { itemKey: string; sent(): void }) {
  const [text, setText] = useState(unsent.get(itemKey) ?? '')
  const [state, setState] = useState<'ready' | 'sending' | 'failed'>(unsent.has(itemKey) ? 'failed' : 'ready')
  if (!canWrite.value) return null
  const send = async () => {
    const body = text.trim()
    if (!body || state === 'sending') return
    setState('sending')
    const ok = await write(io, 'item.comment', { key: itemKey, body })
    if (!ok) {
      unsent.set(itemKey, text)
      setState('failed')
      return
    }
    unsent.delete(itemKey)
    setText('')
    setState('ready')
    announce('The comment is sent')
    sent()
  }
  return (
    <div class="it-form">
      <TextArea
        aria-label="Write a comment, Markdown. Enter sends, Shift and Enter make a line."
        placeholder="Write a comment"
        rows={2}
        value={text}
        disabled={state === 'sending'}
        onInput={(e) => setText(e.currentTarget.value)}
        onKeyDown={(e) => {
          if (e.key !== 'Enter' || e.shiftKey || e.isComposing) return
          e.preventDefault()
          void send()
        }}
      />
      {state === 'sending' && <p class="s m">Sending</p>}
      {state === 'failed' && (
        <div class="f">
          <span class="s">The comment did not go out.</span>
          <Button small onClick={() => void send()}>
            Try again
          </Button>
        </div>
      )}
    </div>
  )
}

export function Comments({ item, changed }: Props) {
  const now = new Date()
  const show = pictures(item.images)
  return (
    <Section title="Comments" count={item.commentCount}>
      {item.commentsNote && <p class="s m">{item.commentsNote}</p>}
      <ul class="it-list">
        {item.comments?.map((c) => (
          <li key={c.id} class="it-comment">
            <Avatar name={c.author ?? '?'} />
            <div class="grow">
              <div class="s m">
                <b>{c.author ?? 'Unknown'}</b> {age(c.at, now)}{' '}
                <a href={c.url} target="_blank" rel="noopener noreferrer">
                  Open
                </a>
              </div>
              <Markdown text={c.body} image={show} />
            </div>
          </li>
        ))}
      </ul>
      <CommentBox itemKey={item.key} sent={changed} />
    </Section>
  )
}

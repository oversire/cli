// The words of an item: the description with its editor, and the comments.
import { useEffect, useRef, useState } from 'preact/hooks'
import { pictures } from '../../api/blobs'
import { canWrite, inOversire } from '../../api/session'
import type { ItemComment, ItemDraft, ItemView } from '../../api/wire/work'
import { Avatar } from '../../ui/Avatar'
import { announce } from '../../ui/announce'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { IconButton } from '../../ui/IconButton'
import { Markdown } from '../../ui/Markdown'
import { Menu } from '../../ui/Menu'
import { useKeptFocus } from '../../ui/roving'
import { Section } from '../../ui/Section'
import { StaleNote } from '../../ui/StaleNote'
import { TextArea } from '../../ui/TextArea'
import { toast } from '../../ui/toast'
import { copy, io } from '../work-kit/ItemMenu'
import { age } from '../work-kit/item'
import { base64 } from '../work-kit/NewItem'
import { itemView } from '../work-kit/reads'
import { write } from '../work-kit/state'
import { UnsentMark } from '../work-kit/UnsentMark'
import { canChange, run, writable } from './data'
import { agentName, type Base, baseOf, newerText } from './model'
import { FieldMark } from './unsent'

type Props = { item: ItemView; changed(): void }

const draftKey = (key: string) => `oversire.draft.body.${key}`
// The words that the draft started from.
const baseKey = (key: string) => `oversire.draft.base.${key}`

const fail = (err: unknown) =>
  toast({ title: err instanceof Error ? err.message : String(err), state: 'fail' })

// Saves the description. A save that fails can still reach the tracker, so the page reads again and tells it.
// A save that stops because the ticket has a newer text gives the ticket.
async function save(key: string, body: string, base: Base): Promise<boolean | ItemView> {
  const r = await io.act('item.edit', { key, body, revision: base.revision }).catch(() => undefined)
  if (r?.status === 'ok') return true
  const now = await itemView(key).catch(() => undefined)
  const there = (now?.body ?? '').trim() === body.trim()
  if (!there && now && newerText(base, now)) return now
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

// The newer text of the ticket, so the person can compare it with the field.
function Now({ text }: { text: string }) {
  return (
    <div class="box">
      <p class="s m">The ticket has this text now:</p>
      <Markdown text={text || 'No description.'} />
    </div>
  )
}

type Draft = { start: string; base: Base }

function Editor({ item, changed, start, base: from, onClose }: Props & Draft & { onClose(): void }) {
  const [text, setText] = useState(start)
  const [base, setBase] = useState(from)
  const [newer, setNewer] = useState<ItemView>() // the save stopped on this one
  const [seen, setSeen] = useState<string>() // the newer text, after "Read again"
  const [before, setBefore] = useState<string>() // the text before Tidy
  const [busy, setBusy] = useState(false)
  const form = useRef<HTMLFormElement>(null)
  const { key } = item
  useEffect(() => form.current?.querySelector('textarea')?.focus(), [])
  const change = (value: string) => {
    setText(value)
    localStorage.setItem(draftKey(key), value)
    localStorage.setItem(baseKey(key), JSON.stringify(base))
  }
  const end = () => {
    localStorage.removeItem(draftKey(key))
    localStorage.removeItem(baseKey(key))
    onClose()
  }
  const submit = async () => {
    setBusy(true)
    const saved = await save(key, text, base)
    setBusy(false)
    if (!saved) return
    if (saved !== true) return setNewer(saved)
    announce('The description is saved')
    changed()
    end()
  }
  const readAgain = (now: ItemView) => {
    const next = baseOf(now)
    setBase(next)
    localStorage.setItem(baseKey(key), JSON.stringify(next))
    setSeen(now.body ?? '')
    setNewer(undefined)
    changed()
    form.current?.querySelector('textarea')?.focus()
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
      {seen !== undefined && <Now text={seen} />}
      <TextArea
        aria-label="Description, Markdown"
        rows={16}
        value={text}
        onInput={(e) => change(e.currentTarget.value)}
      />
      {newer && <StaleNote onRead={() => readAgain(newer)} />}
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
  const [editing, setEditing] = useState<Draft>()
  const edit = () => {
    const kept = unsaved ? localStorage.getItem(baseKey(item.key)) : null
    const base = kept ? (JSON.parse(kept) as Base) : baseOf(item)
    setEditing({ start: unsaved ? draft : body, base })
  }
  const draft = localStorage.getItem(draftKey(item.key))
  const body = item.body ?? ''
  const unsaved = draft !== null && draft !== body
  return (
    <Section
      title="Description"
      mark={<FieldMark item={item} field="body" />}
      end={
        writable(item) &&
        !editing && (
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
            <Button small data-fid="edit" onClick={edit}>
              {unsaved ? 'Continue the draft' : 'Edit'}
            </Button>
          </>
        )
      }
    >
      {editing ? (
        <Editor item={item} changed={changed} {...editing} onClose={() => setEditing(undefined)} />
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

type CommentProps = Props & { comment: ItemComment }

function CommentEdit({ item, comment, changed, onClose }: CommentProps & { onClose(): void }) {
  const [text, setText] = useState(comment.body)
  const [base, setBase] = useState(comment.body)
  const [newer, setNewer] = useState<string>() // the save stopped on this text
  const [seen, setSeen] = useState<string>() // the newer text, after "Read again"
  const [busy, setBusy] = useState(false)
  const form = useRef<HTMLFormElement>(null)
  const field = () => form.current?.querySelector('textarea')?.focus()
  useEffect(field, [])
  const submit = async () => {
    if (busy) return
    setBusy(true)
    // The store has no guard for a comment, so the page reads it again before the write.
    const view = await itemView(item.key).catch(() => undefined)
    const now = view?.comments?.find((c) => c.id === comment.id)?.body
    if (now !== undefined && now !== base) setNewer(now)
    else if (await write(io, 'item.editComment', { key: item.key, id: comment.id, body: text })) {
      toast({ title: 'Saved', state: 'pass' })
      changed()
      onClose()
    }
    setBusy(false)
  }
  const readAgain = (now: string) => {
    setBase(now)
    setSeen(now)
    setNewer(undefined)
    changed()
    field()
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
      {seen !== undefined && <Now text={seen} />}
      <TextArea
        aria-label="Edit the comment, Markdown"
        rows={3}
        value={text}
        onInput={(e) => setText(e.currentTarget.value)}
      />
      {newer !== undefined && <StaleNote onRead={() => readAgain(newer)} />}
      <div class="f end">
        <Button kind="ghost" onClick={onClose}>
          Cancel
        </Button>
        <Button type="submit" kind="main" disabled={!text.trim()} aria-disabled={busy}>
          Save
        </Button>
      </div>
    </form>
  )
}

async function removeComment(key: string, id: string, changed: () => void): Promise<void> {
  const body = 'The text goes out of the ticket.'
  if (!(await ask({ title: 'Delete this comment?', body, yes: 'Delete', risk: true }))) return
  if (!(await write(io, 'item.deleteComment', { key, id }))) return
  toast({ title: 'The comment is deleted', state: 'pass' })
  changed()
}

function Comment({ item, comment: c, changed, show }: CommentProps & { show: ReturnType<typeof pictures> }) {
  const [editing, setEditing] = useState(false)
  const row = useRef<HTMLLIElement>(null)
  const close = () => {
    setEditing(false)
    row.current?.querySelector<HTMLElement>('[aria-haspopup]')?.focus()
  }
  const copyText = { label: 'Copy text', icon: 'copy' as const, run: () => void copy(c.body) }
  return (
    <li ref={row} class="it-comment">
      <Avatar name={c.author ?? '?'} />
      <div class="grow">
        <div class="s m f it-wrap">
          <span>
            <b>{c.author ?? 'Unknown'}</b> {c.agent && <span>with {agentName(c.agent)}</span>}{' '}
            {age(c.at, new Date())} ago{c.edited ? ' · edited' : ''}
          </span>
          {c.unsent && item.unsent && <UnsentMark tracker={item.unsent.tracker} />}
          {!c.unsent && !inOversire(c.url) && (
            <a href={c.url} target="_blank" rel="noopener noreferrer">
              Open
            </a>
          )}
          <span class="grow" />
          {canChange(item, 'commentEdit') && (
            <Menu
              trigger={<IconButton small icon="more" label="Actions of the comment" />}
              items={
                // The tracker does not have the comment yet, so there is nothing to edit or delete there.
                c.unsent
                  ? [copyText]
                  : [
                      { label: 'Edit', run: () => setEditing(true) },
                      copyText,
                      'separator',
                      { label: 'Delete', risk: true, run: () => void removeComment(item.key, c.id, changed) },
                    ]
              }
            />
          )}
        </div>
        {editing ? (
          <CommentEdit item={item} comment={c} changed={changed} onClose={close} />
        ) : (
          <Markdown text={c.body} image={show} />
        )}
      </div>
    </li>
  )
}

export function Comments({ item, changed }: Props) {
  const show = pictures(item.images)
  const kept = useKeptFocus<HTMLUListElement>('li', 'button')
  return (
    <Section title="Comments" count={item.commentCount}>
      {item.commentsNote && <p class="s m">{item.commentsNote}</p>}
      <ul class="it-list" {...kept}>
        {item.comments?.map((c) => (
          <Comment key={c.id} item={item} comment={c} changed={changed} show={show} />
        ))}
      </ul>
      {writable(item) && <CommentBox itemKey={item.key} sent={changed} />}
    </Section>
  )
}

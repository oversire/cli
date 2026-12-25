// The notes and the rounds of a review.
import type { ComponentChildren } from 'preact'
import { useLayoutEffect, useRef, useState } from 'preact/hooks'
import { errorText } from '../../api/client'
import type { ReviewComment, ReviewRound } from '../../api/wire/review'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import { TextArea } from '../../ui/TextArea'
import { toast } from '../../ui/toast'
import type { ReviewClient } from './api'
import { ago, codeAnchor, count, linesLabel, roundMark } from './model'

type WriterProps = {
  label: string
  yes: string
  text: string
  onText(text: string): void
  save(): Promise<unknown>
  cancel(): void
  focus?: { current: boolean } // take the focus one time
}

// A text field for a note. Mod and Enter save, Esc cancels.
export function Writer({ label, yes, text, onText, save, cancel, focus }: WriterProps) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const box = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    if (focus && !focus.current) return
    if (focus) focus.current = false
    box.current?.querySelector('textarea')?.focus()
  })
  const run = async () => {
    if (busy || !text.trim()) return
    setBusy(true)
    setError('')
    try {
      await save()
    } catch (err) {
      setError(errorText(err))
      box.current?.querySelector('textarea')?.focus()
    }
    setBusy(false)
  }
  return (
    <div class="rv-note" ref={box}>
      <TextArea
        aria-label={label}
        value={text}
        onInput={(e) => onText(e.currentTarget.value)}
        onKeyDown={(e) => {
          if (e.key === 'Escape') cancel()
          else if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) void run()
          else return
          e.preventDefault()
        }}
      />
      {error && (
        <p class="s rv-msg" role="alert">
          <Status state="fail">{error}</Status>
        </p>
      )}
      <div class="f end">
        <Button small kind="ghost" onClick={cancel}>
          Cancel
        </Button>
        <Button small disabled={busy || !text.trim()} onClick={() => void run()}>
          {yes}
        </Button>
      </div>
    </div>
  )
}

const STATE_TEXT = { pending: 'Not sent', submitted: 'Sent', answered: 'Answered' }

type NoteProps = {
  note: ReviewComment
  client: ReviewClient | undefined // none: the page only reads
  place?: ComponentChildren // where the note is, when it does not show at its line
}

export function Note({ note, client, place }: NoteProps) {
  const [text, setText] = useState<string>() // the text while the user edits
  const a = codeAnchor(note)
  const where = a ? linesLabel(a) : 'this block'

  const remove = async (by: ReviewClient) => {
    try {
      await by.deleteNote(note)
    } catch (err) {
      return toast({ title: 'The note is not deleted', body: errorText(err), state: 'fail' })
    }
    const again = () => by.addNote(note.key, { anchor: note.anchor, text: note.text })
    toast({
      title: 'The note is deleted',
      actions: [
        {
          label: 'Undo',
          run: () =>
            void again().catch((err) =>
              toast({ title: 'The note is lost', body: errorText(err), state: 'fail' }),
            ),
        },
      ],
    })
  }

  return (
    <article class="rv-note" aria-label={`Note on ${where}`}>
      <p class="f s m rv-wrap">
        <b>You</b>
        <span>{STATE_TEXT[note.state]}</span>
        {note.round > 0 && <span>round {note.round}</span>}
        {place}
      </p>
      {text === undefined || !client ? (
        <p class="rv-text">{note.text}</p>
      ) : (
        <Writer
          label={`Change the note on ${where}`}
          yes="Save"
          text={text}
          onText={setText}
          cancel={() => setText(undefined)}
          save={async () => {
            await client.editNote(note, text)
            setText(undefined)
            announce('The note is saved')
          }}
        />
      )}
      {note.reply && (
        <div class="rv-reply">
          <b class="s">The agent</b>
          <p class="rv-text">{note.reply}</p>
        </div>
      )}
      {client && note.state === 'pending' && text === undefined && (
        <div class="f end">
          <Button small kind="ghost" onClick={() => setText(note.text)}>
            Edit
          </Button>
          <Button small kind="ghost" onClick={() => void remove(client)}>
            Delete
          </Button>
        </div>
      )}
    </article>
  )
}

export function Rounds({ rounds }: { rounds: ReviewRound[] }) {
  if (!rounds.length) return null
  return (
    <Section title="Rounds" count={rounds.length}>
      <ol class="rv-rounds">
        {rounds.map((r) => {
          const mark = roundMark(r)
          return (
            <li key={`${r.item ?? ''}${r.n}`}>
              <p class="f rv-wrap">
                <b>
                  {r.item ? `${r.item} · ` : ''}Round {r.n}
                </b>
                <span>{r.verdict === 'approve' ? 'Approve' : 'Request changes'}</span>
                {r.count > 0 && <span class="m">{count(r.count, 'note')}</span>}
                <Status state={mark.state}>{mark.word}</Status>
                <span class="s m">{ago(r.submittedAt, Date.now())}</span>
              </p>
              {r.summary && <p class="rv-text s">{r.summary}</p>}
              {r.error && <p class="s">{r.error}</p>}
              {r.trackerError && <p class="s">Tracker: {r.trackerError}</p>}
            </li>
          )
        })}
      </ol>
    </Section>
  )
}

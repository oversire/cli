// The plan desk: the blocks of a plan, the notes and the verdict.
import { useMemo, useRef, useState } from 'preact/hooks'
import { canWrite } from '../../api/session'
import type { PlanBlock, ReviewComment, ReviewDetail, Verdict } from '../../api/wire/review'
import type { RouteProps } from '../../shell/registry'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Markdown } from '../../ui/Markdown'
import { PageHead } from '../../ui/PageHead'
import { Section } from '../../ui/Section'
import { ReviewClient, useDetail } from './api'
import { count, pendingComments, rowMark } from './model'
import { Note, Rounds, Writer } from './notes'
import { SubmitDialog } from './submit'
import './review.css'

type BlockProps = {
  block: PlanBlock
  notes: ReviewComment[]
  reviewKey: string
  client: ReviewClient | undefined // none: the page only reads
}

function Block({ block, notes, reviewKey, client }: BlockProps) {
  const [draft, setDraft] = useState<{ text: string; open: boolean }>({ text: '', open: false })
  const opener = useRef<HTMLDivElement>(null)
  const title = block.heading || 'Introduction'
  const close = (text: string) => {
    opener.current?.querySelector('button')?.focus()
    setDraft({ text, open: false })
  }
  return (
    <Section
      title={title}
      end={
        client && (
          <div ref={opener}>
            <Button
              small
              icon="note"
              aria-label={`Write a note on ${title}`}
              onClick={() => setDraft({ ...draft, open: true })}
            >
              Write a note
            </Button>
          </div>
        )
      }
    >
      <Markdown text={block.markdown} />
      {notes.map((c) => (
        <Note key={c.id} note={c} client={client} />
      ))}
      {client && draft.open && (
        <Writer
          label={`Note on ${title}`}
          yes="Add note"
          text={draft.text}
          onText={(text) => setDraft({ text, open: true })}
          cancel={() => close(draft.text)}
          save={async () => {
            const anchor = { block: block.id }
            await client.addNote(reviewKey, { kind: 'plan', anchor, text: draft.text })
            announce('The note is added')
            close('')
          }}
        />
      )}
    </Section>
  )
}

const blockOf = (c: ReviewComment): string | undefined => ('block' in c.anchor ? c.anchor.block : undefined)

function Body({ detail, client }: { detail: ReviewDetail; client: ReviewClient | undefined }) {
  const blocks = detail.plan?.blocks ?? []
  const known = new Set(blocks.map((b) => b.id))
  const lost = detail.comments.filter((c) => !known.has(blockOf(c) ?? ''))
  const subitems = detail.plan?.subitems ?? []
  if (!detail.plan) return <p class="empty">This review has no plan.</p>
  return (
    <>
      {lost.length > 0 && (
        <Section title="Notes on removed blocks" count={lost.length}>
          {lost.map((c) => (
            <Note key={c.id} note={c} client={client} />
          ))}
        </Section>
      )}
      {blocks.map((b) => (
        <Block
          key={b.id}
          block={b}
          notes={detail.comments.filter((c) => blockOf(c) === b.id)}
          reviewKey={detail.summary.key}
          client={client}
        />
      ))}
      {subitems.length > 0 && (
        <Section title="Sub-items" count={subitems.length}>
          <ul class="rv-targets">
            {subitems.map((s) => (
              <li key={s.key ?? s.title}>
                {s.key ? <Link to={`item/${s.key}`}>{s.key}</Link> : null} {s.title}
              </li>
            ))}
          </ul>
        </Section>
      )}
      <Rounds rounds={detail.rounds} />
    </>
  )
}

function answer(d: ReviewDetail): string {
  const blocks = count(d.plan?.blocks.length ?? 0, 'block')
  const subitems = count(d.plan?.subitems?.length ?? 0, 'sub-item')
  return `${rowMark(d.summary).word}. ${blocks}, ${subitems}, version ${d.plan?.version ?? 0}.`
}

function Desk({ reviewKey, machine }: { reviewKey: string; machine: string | undefined }) {
  const detail = useDetail({ key: reviewKey, kind: 'plan', machine, fold: false })
  const client = useMemo(() => new ReviewClient(machine, () => void detail.reload()), [machine])
  const [verdict, setVerdict] = useState<Verdict>()
  const data = detail.data.value
  const notes = data ? pendingComments(data.comments).length : 0
  const writes = canWrite.value && data?.plan !== undefined
  return (
    <div class="pg">
      <PageHead
        title={data?.plan?.title || `Plan of ${reviewKey}`}
        crumb={[
          { to: 'work/review', label: 'Review' },
          { to: `item/${reviewKey}`, label: reviewKey },
        ]}
        answer={data && answer(data)}
        actions={
          writes && (
            <>
              <Button kind={notes ? 'main' : 'default'} onClick={() => setVerdict('requestChanges')}>
                {notes ? `Request changes (${count(notes, 'note')})` : 'Request changes'}
              </Button>
              <Button kind={notes ? 'default' : 'main'} onClick={() => setVerdict('approve')}>
                Approve plan
              </Button>
            </>
          )
        }
      />
      <div class="rv">
        <Loaded of={detail}>{(d) => <Body detail={d} client={writes ? client : undefined} />}</Loaded>
      </div>
      {data && writes && verdict && (
        <SubmitDialog
          detail={data}
          client={client}
          initial={verdict}
          onClose={() => setVerdict(undefined)}
          onApproved={undefined}
        />
      )}
    </div>
  )
}

export function PlanDesk({ params, query }: RouteProps) {
  const key = (params.key ?? '').toUpperCase()
  const machine = query.get('machine') ?? undefined
  return <Desk key={`${machine}:${key}`} reviewKey={key} machine={machine} />
}

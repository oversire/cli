// The questions of all machines. An answer goes out after 5 s.
import { errorText, headers } from '../../api/client'
import { session } from '../../api/session'
import type { NeedsRow } from '../../api/wire/work'
import { Button } from '../../ui/Button'
import { LinkButton } from '../../ui/LinkButton'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { toast } from '../../ui/toast'
import { age } from '../work-kit/item'
import { delayed, needsNow, questions } from './data'
import { type Question, questionOf } from './model'

// A tab can close while the answer goes out, so the request has keepalive. A failure is an Error with its text.
async function post(q: Question, choice: string): Promise<void> {
  const [, machine, ...rest] = q.id.split(':')
  const id = rest.join(':')
  const item = q.items[0]?.id ?? ''
  const here = machine === session.value?.machine
  const res = await fetch(
    here ? `/v1/questions/${encodeURIComponent(id)}/answer` : '/v1/actions/question.answer',
    {
      method: 'POST',
      keepalive: true,
      headers: headers({ 'Content-Type': 'application/json' }),
      body: JSON.stringify(
        here
          ? { id, items: [{ id: item, choices: [choice] }] }
          : { args: { id: q.id, answers: { [item]: choice } } },
      ),
    },
  )
  const out = (await res.json().catch(() => ({}))) as Partial<
    Record<'error' | 'message' | 'summary' | 'status' | 'result', string>
  >
  const sent = res.ok && (here ? out.result === 'sent' : out.status === 'ok')
  if (!sent) throw new Error(out.error ?? out.message ?? out.summary ?? `HTTP ${res.status}`)
}

function answer(q: Question, choice: string): void {
  delayed.hold(q.id, async () => {
    try {
      await post(q, choice)
    } catch (err) {
      toast({ title: errorText(err), state: 'fail' })
    }
    await Promise.all([questions.reload(), needsNow.reload()])
  })
  const undo = () => {
    if (!delayed.undo(q.id)) toast({ title: 'The answer is sent already.' })
  }
  toast({
    title: `"${choice}" goes to ${q.key ?? 'the agent'} in 5 s`,
    actions: [{ label: 'Undo', run: undo }],
  })
}

// The options of a question with one item and one choice are buttons on the second line.
function Options({ q }: { q: Question }) {
  const [item, more] = q.items
  const one = q.answerable && item && !more && (item.kind === 'single' || item.kind === 'approve')
  if (!one || !item.options.length) return null
  return (
    <span class="opts">
      {item.options.map((o, i) => (
        <Button key={o} small kind={i ? 'default' : 'main'} onClick={() => answer(q, o)}>
          {o}
        </Button>
      ))}
    </span>
  )
}

export function Questions({ list, rows }: { list: Question[]; rows: NeedsRow[] }) {
  const shown = list.filter((q) => !delayed.held.value.has(q.id))
  if (!shown.length) return null
  const now = new Date()
  return (
    <Section title="Questions" count={shown.length}>
      <Rows label="Questions" cols="ask">
        {shown.map((q) => {
          const to = `needs/${encodeURIComponent(q.id)}`
          return (
            <Row
              key={q.id}
              id={q.id}
              to={to}
              title={q.items.map((i) => i.text).join(' / ') || 'Asks a question'}
              state="you"
              ticket={q.key ?? ''}
              sub={
                <>
                  {rows.find((r) => questionOf(r) === q.id)?.title}
                  <Options q={q} />
                </>
              }
              cells={[<span class="age fact">{age(q.askedAt, now)}</span>]}
              actions={
                <>
                  <LinkButton small to={to}>
                    Answer
                  </LinkButton>
                  <span class="gap" />
                </>
              }
              showActions
            />
          )
        })}
      </Rows>
    </Section>
  )
}

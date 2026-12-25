// The page of one question: needs/:id?machine=.
import { errorText, get, send } from '../../api/client'
import { resource } from '../../api/resource'
import { canWrite, session } from '../../api/session'
import type { QuestionRow, SessionRow } from '../../api/wire/daemon'
import type { RunnerAnswer } from '../../api/wire/work-order'
import type { RouteProps } from '../../shell/registry'
import { Button } from '../../ui/Button'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { PageHead } from '../../ui/PageHead'
import { Status } from '../../ui/Status'
import { toast } from '../../ui/toast'
import { act, questionList, sessionList, useData, useNow, usePoll } from './api'
import { delayed } from './delayed'
import { sessionPath } from './model'
import { KeepGoing, QuestionForm, results, undo } from './Question'
import {
  denyText,
  findQuestion,
  givenText,
  rawID,
  resultMark,
  runtimeName,
  titleOf,
  waitText,
} from './questionModel'

const questionPath = (q: QuestionRow) => `needs/${encodeURIComponent(q.id)}`

// The answer that a closed question got.
function Given({ q }: { q: QuestionRow }) {
  const path = `/v1/questions/${encodeURIComponent(rawID(q.id))}/given` as const
  const given = useData(
    resource(
      `sessions.given:${q.id}`,
      (signal) => get<{ answer: RunnerAnswer | null }>(path, { query: { machine: q.machine }, signal }),
      {},
    ),
  )
  const items = given.data.value?.answer?.items
  if (!items) return <Status state="pass">This question has an answer</Status>
  return (
    <p>
      <Status state="pass">Answered</Status> {givenText(q.items, items)}
    </p>
  )
}

async function dismiss(q: QuestionRow): Promise<void> {
  try {
    if (q.machine === session.value?.machine) {
      await send('POST', `/v1/questions/${encodeURIComponent(rawID(q.id))}/dismiss`, {})
    } else await act('question.dismiss', { id: q.id })
    toast({ title: 'The question is hidden.' })
  } catch (err) {
    toast({ title: errorText(err), state: 'fail' })
  }
  await questionList().reload()
}

function Body({ q, row, now }: { q: QuestionRow; row: SessionRow | undefined; now: number }) {
  const out = results.value[q.id]
  if (delayed.held.value.has(q.id)) {
    return (
      <p class="f sq-wrap">
        <Status state="wait">The answer goes out in 5 s.</Status>
        <Button small onClick={() => undo(q)}>
          Undo
        </Button>
      </p>
    )
  }
  if (out && out.result !== 'error')
    return <Status state={resultMark(out).state}>{resultMark(out).word}</Status>
  if (q.state === 'answered') return <Given q={q} />
  if (q.state === 'raced') return <Status state="warn">Already answered</Status>
  if (q.state === 'gone') return <Status state="stop">The question is gone</Status>
  const deny = denyText(q.expiresAt, now)
  return (
    <>
      {out && <Status state="fail">{resultMark(out).word}</Status>}
      {q.answerable ? (
        <>
          <QuestionForm q={q} />
          <KeepGoing q={q} now={now} />
          {deny && <p class="m">{deny}</p>}
        </>
      ) : (
        <div class="sq-form">
          {q.items.map((item) => (
            <p key={item.id}>{item.text}</p>
          ))}
          <Status state="you">{`Answer in ${runtimeName(row?.runtime)}`}</Status>
        </div>
      )}
      {canWrite.value && (
        <div class="f">
          <Button kind="ghost" small onClick={() => void dismiss(q)}>
            Dismiss
          </Button>
        </div>
      )}
    </>
  )
}

export function NeedsPage({ params, query }: RouteProps) {
  const questions = useData(questionList())
  const sessions = useData(sessionList())
  usePoll(questions, sessions)
  const now = useNow()
  const all = questions.data.value?.questions ?? []
  const q = findQuestion(all, params.id ?? '', query.get('machine') ?? session.value?.machine)
  const row = sessions.data.value?.sessions.find((s) => s.machine === q?.machine && s.id === q?.session)
  const next = all.find((n) => n.state === 'open' && n.answerable && n.id !== q?.id)
  const waits = q?.state === 'open' && `${q.harness} on ${q.machine} ${waitText(q.askedAt, now)}`
  return (
    <div class="pg sq sq-needs">
      <PageHead
        title={titleOf(row?.kind)}
        answer={waits || undefined}
        crumb={[{ to: '', label: 'Home' }, ...(q?.key ? [{ to: `item/${q.key}`, label: q.key }] : [])]}
        actions={
          <>
            {row && (
              <LinkButton kind="ghost" to={sessionPath(row)}>
                Open session
              </LinkButton>
            )}
            {next && (
              <LinkButton kind="ghost" to={questionPath(next)}>
                Next question
              </LinkButton>
            )}
          </>
        }
      />
      <Loaded of={questions}>
        {() =>
          q ? (
            <Body key={q.id} q={q} row={row} now={now} />
          ) : (
            <Status state="stop">The question is gone</Status>
          )
        }
      </Loaded>
    </div>
  )
}

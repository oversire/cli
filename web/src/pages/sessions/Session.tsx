// The page of one session, session/:id?machine=, and the same view in the tab of an item.
import { signal } from '@preact/signals'
import { useState } from 'preact/hooks'
import { errorText, send } from '../../api/client'
import { type Resource, resource } from '../../api/resource'
import { canWrite, session } from '../../api/session'
import type { MachineSessions, QuestionRow, SessionRow, SessionSummary } from '../../api/wire/daemon'
import type { RouteProps } from '../../shell/registry'
import { ask } from '../../ui/ask'
import { Box } from '../../ui/Box'
import { Button } from '../../ui/Button'
import { Dialog } from '../../ui/Dialog'
import { Facts } from '../../ui/Facts'
import { IconButton } from '../../ui/IconButton'
import { Link } from '../../ui/Link'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { Markdown } from '../../ui/Markdown'
import { Menu, type MenuItem } from '../../ui/Menu'
import { PageHead } from '../../ui/PageHead'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import { TextArea } from '../../ui/TextArea'
import { toast } from '../../ui/toast'
import { act, questionList, read, sessionList, useData, useNow, usePoll } from './api'
import { Chat } from './Chat'
import { delayed } from './delayed'
import { age, handoff, isOpen, markOf, openQuestion, sessionPath, who } from './model'
import { answerSoon, KeepGoing, undo } from './Question'
import { runtimeName } from './question'
import { TerminalView } from './Terminal'

const summaryOf = (row: SessionRow): Resource<SessionSummary | null> =>
  resource(
    `sessions.summary:${row.machine}:${row.id}`,
    (signal) =>
      read<SessionSummary | null>('session.summary', { id: row.id, machine: row.machine }, signal).then(
        (s) => s ?? null,
      ),
    {},
  )

const summarizing = signal<string | undefined>(undefined)
const asking = signal<SessionRow | undefined>(undefined)

const idOf = (row: SessionRow) => `${row.machine}/${row.id}`

// run shows the failure of a write, then reads the sessions again.
async function run(write: () => Promise<unknown>): Promise<void> {
  try {
    await write()
  } catch (err) {
    toast({ title: errorText(err), state: 'fail' })
  }
  await sessionList().reload()
}

const route = (method: 'POST' | 'PUT', row: SessionRow, what: string, body: object) => {
  const path = `/v1/sessions/${encodeURIComponent(row.id)}/${what}` as const
  return run(() => send(method, path, body, { query: { machine: row.machine } }))
}

async function summarize(row: SessionRow): Promise<void> {
  summarizing.value = idOf(row)
  await run(() => act('session.summarize', { id: row.id, machine: row.machine }))
  await summaryOf(row).reload()
  summarizing.value = undefined
}

async function stop(row: SessionRow): Promise<void> {
  const yes = await ask({
    title: `Stop the session of ${row.key ?? row.title ?? row.id}?`,
    body: 'The agent stops. The worktree and the turns stay.',
    yes: 'Stop',
    risk: true,
  })
  if (yes) await run(() => act('session.stop', { id: row.id, machine: row.machine }))
}

async function copy(text: string): Promise<void> {
  // A plain HTTP page has no clipboard API.
  const area = document.createElement('textarea')
  area.value = text
  document.body.append(area)
  area.select()
  const done = document.execCommand('copy')
  area.remove()
  toast({ title: done ? 'The hand-off note is on the clipboard.' : 'This browser did not copy the note.' })
}

function moreItems(row: SessionRow, write: boolean, live: boolean): MenuItem[] {
  const items: MenuItem[] = []
  const at = session.value
  // Orca shows a terminal only on the screen of the home.
  const onHome = at?.local && at.machine === at.home && row.machine === at.machine
  if (write && onHome && row.runtime === 'orca' && row.key) {
    items.push({ label: 'Open in Orca', run: () => void run(() => act('session.reveal', { key: row.key })) })
  }
  if (write && live && row.view) {
    const view = row.view === 'chat' ? 'terminal' : 'chat'
    const label = view === 'terminal' ? 'Open in a terminal' : 'Back to chat'
    items.push({ label, run: () => void route('POST', row, 'handover', { view }) })
  }
  items.push({
    label: 'Copy hand-off',
    icon: 'copy',
    run: () => void copy(handoff(row, summaryOf(row).data.value ?? undefined)),
  })
  if (write) {
    items.push({ label: 'Summarize', run: () => void summarize(row) })
    items.push({
      label: 'Ask about this session',
      run: () => {
        asking.value = row
      },
    })
  }
  return items
}

function Actions({ row }: { row: SessionRow }) {
  const write = canWrite.value
  const live = isOpen(markOf(row, false))
  return (
    <>
      {row.key && (
        <LinkButton to={`item/${row.key}/changes`} icon="eye">
          Changes
        </LinkButton>
      )}
      {write && live && (
        <Button kind="ghost" icon="stop" onClick={() => void stop(row)}>
          Stop
        </Button>
      )}
      <Button
        kind="ghost"
        onClick={() => window.open(location.href, '_blank', 'noopener,width=960,height=720')}
      >
        Pop out
      </Button>
      <Menu trigger={<IconButton icon="more" label="More" />} items={moreItems(row, write, live)} />
    </>
  )
}

function QuestionBox({ q, now }: { q: QuestionRow; now: number }) {
  const [item, more] = q.items
  const quick = q.answerable && item && !more && (item.kind === 'single' || item.kind === 'approve')
  const held = delayed.held.value.has(q.id)
  return (
    <Box>
      <div class="f wrap">
        <Status state="you">Needs you</Status>
        <b class="grow sq-question">
          {q.items.map((i) => i.text).join(' / ') || 'The agent asks a question.'}
        </b>
        {held ? (
          <Button small onClick={() => undo(q)}>
            Undo
          </Button>
        ) : (
          quick &&
          item.options.map((option, i) => (
            <Button
              key={option}
              small
              kind={i ? 'default' : 'main'}
              onClick={() => answerSoon(q, [{ id: item.id, choices: [option] }])}
            >
              {option}
            </Button>
          ))
        )}
        <LinkButton small kind="ghost" to={`needs/${encodeURIComponent(q.id)}`}>
          Read more
        </LinkButton>
      </div>
      {!held && <KeepGoing q={q} now={now} />}
    </Box>
  )
}

function LimitBox({ row, now }: { row: SessionRow; now: number }) {
  const limit = row.limit
  if (row.state !== 'limited') return null
  const reset = limit?.resetsAt ? new Date(limit.resetsAt) : undefined
  const left = reset ? Math.max(0, Math.ceil((reset.getTime() - now) / 60_000)) : 0
  return (
    <Box>
      <div class="f wrap">
        <Status state="wait">Usage limit</Status>
        <span class="grow">
          {reset
            ? `Resets at ${reset.toLocaleTimeString()}, in ${left} min.`
            : 'The reset time is not known.'}
          {limit?.message && ` ${limit.message}`}
        </span>
        {canWrite.value && (
          <>
            <Button small kind="main" onClick={() => void route('POST', row, 'resume', {})}>
              Resume now
            </Button>
            {limit?.resume === 'planned' && (
              <Button small onClick={() => void route('PUT', row, 'keep-going', { on: false })}>
                Do not resume
              </Button>
            )}
          </>
        )}
      </div>
    </Box>
  )
}

const PARTS = [
  ['done', 'Done'],
  ['files', 'Files'],
  ['decisions', 'Decisions'],
  ['questions', 'Open questions'],
] as const

function Summary({ row }: { row: SessionRow }) {
  const summary = useData(summaryOf(row))
  const busy = summarizing.value === idOf(row)
  const data = summary.data.value
  if (!data && !busy) return null
  return (
    <Section
      title="Summary"
      end={
        data && (
          <>
            <span class="s m">{new Date(data.at).toLocaleString()}</span>
            {canWrite.value && (
              <Button small disabled={busy} onClick={() => void summarize(row)}>
                Summarize again
              </Button>
            )}
          </>
        )
      }
    >
      {busy && <p class="m">The AI writes the summary</p>}
      {data &&
        PARTS.filter(([key]) => data[key].length).map(([key, title]) => (
          <div key={key}>
            <h3 class="s">{title}</h3>
            <ul class="sq-list">
              {data[key].map((line) => (
                <li key={line}>{line}</li>
              ))}
            </ul>
          </div>
        ))}
    </Section>
  )
}

function AskDialog({ row }: { row: SessionRow }) {
  const [question, setQuestion] = useState('')
  const [answer, setAnswer] = useState('')
  const [busy, setBusy] = useState(false)
  const post = async () => {
    setBusy(true)
    setAnswer('')
    try {
      const out = await act('session.about', { id: row.id, machine: row.machine, question })
      setAnswer(out.summary)
    } catch (err) {
      setAnswer(errorText(err))
    }
    setBusy(false)
  }
  return (
    <Dialog
      title="Ask about this session"
      width={640}
      onClose={() => {
        asking.value = undefined
      }}
    >
      <p class="m">The AI reads the transcript. The agent of the session gets no text.</p>
      <form
        class="sq-form"
        onSubmit={(e) => {
          e.preventDefault()
          void post()
        }}
      >
        <TextArea
          aria-label="Question"
          value={question}
          onInput={(e) => setQuestion(e.currentTarget.value)}
        />
        <div class="f end">
          <Button type="submit" kind="main" disabled={busy || !question.trim()}>
            {busy ? 'The AI reads' : 'Ask'}
          </Button>
        </div>
      </form>
      <div role="status">{answer && <Markdown text={answer} />}</div>
    </Dialog>
  )
}

// The question box, the limit box, the view, the facts and the summary.
function SessionBody({ row, now }: { row: SessionRow; now: number }) {
  const questions = useData(questionList())
  const q = openQuestion(questions.data.value?.questions ?? [], row)
  const View = row.view === 'chat' ? Chat : TerminalView
  return (
    <>
      {q && <QuestionBox q={q} now={now} />}
      <LimitBox row={row} now={now} />
      <View key={`${idOf(row)}/${row.view}`} row={row} />
      <Facts
        items={[
          ...(row.key ? [{ term: 'Item', value: <Link to={`item/${row.key}`}>{row.key}</Link> }] : []),
          { term: 'Machine', value: row.machine },
          { term: 'Agent', value: row.agent },
          { term: 'Runtime', value: runtimeName(row.runtime) },
          ...(row.repo ? [{ term: 'Repository', value: row.repo }] : []),
          ...(row.branch ? [{ term: 'Branch', value: row.branch }] : []),
        ]}
      />
      <Summary key={idOf(row)} row={row} />
      {asking.value && idOf(asking.value) === idOf(row) && <AskDialog row={row} />}
    </>
  )
}

const since = (row: SessionRow, asked: boolean, now: number) =>
  `${who(row)}. ${markOf(row, asked).word} since ${age(row.since, now)}.`

export function SessionPage({ params, query }: RouteProps) {
  const sessions = useData(sessionList())
  const questions = useData(questionList())
  usePoll(sessions, questions)
  const now = useNow()
  const machine = query.get('machine') ?? session.value?.machine ?? ''
  const row = sessions.data.value?.sessions.find((s) => s.id === params.id && s.machine === machine)
  const asked = row && openQuestion(questions.data.value?.questions ?? [], row) !== undefined
  const crumb = [
    { to: 'sessions', label: 'Sessions' },
    ...(row?.key ? [{ to: `item/${row.key}`, label: row.key }] : []),
  ]
  return (
    <div class="pg sq sq-session">
      <PageHead
        title={row?.title || 'Session'}
        answer={row && since(row, asked ?? false, now)}
        crumb={crumb}
        actions={row && <Actions row={row} />}
      />
      {row ? (
        <SessionBody row={row} now={now} />
      ) : (
        <Loaded of={sessions}>{(data) => <Missing data={data} machine={machine} />}</Loaded>
      )}
    </div>
  )
}

function Missing({ data, machine }: { data: MachineSessions; machine: string }) {
  const offline = data.offline?.some((m) => m.machine === machine)
  return (
    <p class="empty">
      {offline ? `${machine} is offline.` : `There is no session with this id on ${machine}.`}
    </p>
  )
}

// The sessions of an item, the live one first.
export function ItemSessions({ params }: RouteProps) {
  const sessions = useData(sessionList())
  const questions = useData(questionList())
  usePoll(sessions, questions)
  const now = useNow()
  const [picked, setPicked] = useState('')
  const key = (params.key ?? '').toUpperCase()
  return (
    <div class="sq sq-session">
      <Loaded of={sessions}>
        {(data) => {
          const live = (row: SessionRow) => Number(isOpen(markOf(row, false)))
          const list = data.sessions
            .filter((s) => s.key?.toUpperCase() === key)
            .sort((a, b) => live(b) - live(a) || Date.parse(b.since) - Date.parse(a.since))
          const row = list.find((s) => idOf(s) === picked) ?? list[0]
          if (!row) {
            return (
              <div class="empty">
                <p>No session works on {key}.</p>
                {canWrite.value && (
                  <Button kind="main" onClick={() => void run(() => act('session.start', { key }))}>
                    Start session
                  </Button>
                )}
              </div>
            )
          }
          const asked = openQuestion(questions.data.value?.questions ?? [], row) !== undefined
          return (
            <>
              {list.length > 1 && (
                <fieldset class="f wrap sq-picks">
                  <legend class="sr">Session</legend>
                  {list.map((s) => (
                    <Button
                      key={idOf(s)}
                      small
                      kind={s === row ? 'main' : 'default'}
                      aria-pressed={s === row}
                      onClick={() => setPicked(idOf(s))}
                    >
                      {`${s.agent} on ${s.machine}, ${markOf(s, false).word}`}
                    </Button>
                  ))}
                </fieldset>
              )}
              <div class="f wrap">
                <p class="grow">
                  <Link to={sessionPath(row)}>{row.title || row.id}</Link>
                  <span class="s m"> {since(row, asked, now)}</span>
                </p>
                <Actions row={row} />
              </div>
              <SessionBody row={row} now={now} />
            </>
          )
        }}
      </Loaded>
    </div>
  )
}

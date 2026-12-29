// "Where it stands": what runs now, what waits for the user, what changed since the last look, and the status of the session.
import { useState } from 'preact/hooks'
import { canWrite } from '../../api/session'
import type { CatchNow, CatchPending, CatchStatus, CatchUp, ItemView } from '../../api/wire/work'
import { Box } from '../../ui/Box'
import { Button } from '../../ui/Button'
import { Checkbox } from '../../ui/Checkbox'
import { Dialog } from '../../ui/Dialog'
import { Field } from '../../ui/Field'
import { Link } from '../../ui/Link'
import { LinkButton } from '../../ui/LinkButton'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import type { StatusKind } from '../../ui/StatusGlyph'
import { Tag } from '../../ui/Tag'
import { TextInput } from '../../ui/TextInput'
import { age, dayTime } from '../work-kit/item'
import type { statuses } from '../work-kit/reads'
import { itemPath, post, run, useAction, useCatchUp, useProjects } from './data'
import { checkReport } from './model'

const MARKS: Record<string, { state: StatusKind; word: string }> = {
  merged: { state: 'pass', word: 'Merged' },
  failed: { state: 'fail', word: 'Failed' },
  yours: { state: 'you', word: 'Yours' },
  works: { state: 'run', word: 'Works' },
  todo: { state: 'wait', word: 'To do' },
  release: { state: 'pass', word: 'Released' },
  note: { state: 'idle', word: 'Note' },
}

const mark = (id: string) => MARKS[id] ?? { state: 'idle' as const, word: id }

const STATES: Record<string, { state: StatusKind; word: string }> = {
  working: { state: 'run', word: 'Working' },
  done: { state: 'pass', word: 'Looks done' },
  unfinished: { state: 'warn', word: 'Not finished' },
  blocked: { state: 'you', word: 'Blocked on you' },
  stuck: { state: 'fail', word: 'Looks stuck' },
}

const TRACKERS: Record<string, string> = { plane: 'Plane', bigtimer: 'Big Timer', oversire: 'OverSire' }

const WORDS: Record<string, string> = { 'review.submitted': 'review', 'comment.created': 'comment' }

const ask = (key: string, text: string) => run('session.send', { key, text })

function NowLine({ item, now }: { item: ItemView; now: CatchNow }) {
  const { key } = now
  const to = {
    reviewCode: ['Review the change', `item/${key}/changes`],
    reviewPlan: ['Review the plan', `work/review/${key}`],
    answer: ['Answer', `item/${key}/session`],
    continueSession: ['Open session', `item/${key}/session`],
  }[now.action ?? '']
  const look = mark(now.mark)
  return (
    <div class="f it-wrap">
      <Status state={look.state}>{look.word}</Status>
      {key !== item.key && <Link to={`item/${key}`}>{key}</Link>}
      <span class="grow">{now.text}</span>
      {to?.[1] && (
        <LinkButton small to={to[1]} data-fid="now">
          {to[0]}
        </LinkButton>
      )}
    </div>
  )
}

function Point({ point, item, changed }: { point: CatchPending; item: ItemView; changed(): void }) {
  const key = point.key ?? item.key
  const choice = point.kind === 'choice' && canWrite.value
  return (
    <li class="f it-wrap">
      <Status state={point.kind === 'notPushed' ? 'idle' : 'you'}>
        {point.kind === 'choice' ? `Choice not confirmed: ${point.text}` : point.text}
      </Status>
      {point.yours && <Tag>you</Tag>}
      <span class="grow" />
      {key !== item.key && <Link to={`item/${key}`}>{key}</Link>}
      {choice && (
        <>
          <Button
            small
            onClick={async () => {
              if (await post(itemPath(item.key, '/catch-up/confirm'), { id: point.id })) changed()
            }}
          >
            Confirm
          </Button>
          <Button
            small
            kind="ghost"
            onClick={() => void ask(key, `Why did you choose this: ${point.text}? Answer in 2 sentences.`)}
          >
            Ask why
          </Button>
        </>
      )}
    </li>
  )
}

const count = (n: number, one: string) => (n ? [`${n} ${one}${n === 1 ? '' : 's'}`] : [])

function Since({ catchUp }: { catchUp: CatchUp }) {
  const c = catchUp.counts
  const counts = [
    ...count(c.commits, 'commit'),
    ...count(c.ciFails, 'CI fail').map((s) => (c.ciFixed ? `${s}, ${c.ciFixed} fixed` : s)),
    ...count(c.releases, 'release'),
    ...count(c.merges, 'merge'),
    ...count(c.questions, 'question'),
  ]
  const lines = catchUp.recap?.lines.length ? catchUp.recap.lines : catchUp.lines
  return (
    <div>
      <p class="s m">
        {catchUp.since ? `Since you looked ${age(catchUp.since, new Date())} ago: ` : ''}
        {counts.join(', ') || 'No commit, CI run, release or question.'}
      </p>
      <ul class="it-list">
        {lines.map((l) => (
          <li key={l.ids.join() + l.text} class="f">
            <Status state={mark(l.mark).state}>{l.text}</Status>
            <span class="grow" />
            {l.at && <span class="s m">{dayTime(l.at)}</span>}
          </li>
        ))}
      </ul>
    </div>
  )
}

// The ticks stay in the page, also when the user moves between the tabs.
const ticked = new Map<string, ReadonlySet<number>>()

function Report({ onClose, send }: { onClose(): void; send(failure: string): void }) {
  const [text, setText] = useState('')
  return (
    <Dialog title="Report a failure" onClose={onClose}>
      <form
        class="it-form"
        onSubmit={(e) => {
          e.preventDefault()
          if (!text.trim()) return
          send(text.trim())
          onClose()
        }}
      >
        <Field label="What failed" hint="The agent gets it with the checklist.">
          <TextInput value={text} required onInput={(e) => setText(e.currentTarget.value)} />
        </Field>
        <div class="f end">
          <Button kind="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" kind="main" disabled={!text.trim()}>
            Send
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

function useBlockedState(item: ItemView) {
  const list = useAction<Awaited<ReturnType<typeof statuses>>>(
    'project.statuses',
    { project: item.project },
    ['state/feed'],
  ).data.value
  const vendor = useProjects().data.value?.projects.find((p) => p.identifier === item.project)?.vendor
  const state = list?.find((s) => s.category === 'blocked')
  if (!state || state.id === item.statusId) return undefined
  return { id: state.id, tracker: TRACKERS[vendor ?? ''] ?? 'the tracker' }
}

function Checklist({ item, status, changed }: { item: ItemView; status: CatchStatus; changed(): void }) {
  const id = `${item.key}:${status.at}`
  const [ticks, setTicks] = useState(ticked.get(id) ?? new Set<number>())
  const [reporting, setReporting] = useState(false)
  const blocked = useBlockedState(item)
  const steps = status.steps
  const tick = (i: number, on: boolean) => {
    const next = new Set(ticks)
    if (on) next.add(i)
    else next.delete(i)
    ticked.set(id, next)
    setTicks(next)
  }
  const tell = (failure = '') => void ask(item.key, checkReport(steps, ticks, failure))
  return (
    <>
      <ul class="it-list">
        {steps.map((s, i) => (
          <li key={s.text}>
            <Checkbox label={s.text} checked={ticks.has(i)} onChange={(on) => tick(i, on)} />
          </li>
        ))}
      </ul>
      {canWrite.value && (
        <div class="f it-wrap">
          <Button small onClick={() => tell()}>
            Tell the agent: {steps.filter((_, i) => ticks.has(i)).length} of {steps.length} pass
          </Button>
          <Button small onClick={() => setReporting(true)}>
            Report a failure
          </Button>
          <Button small kind="ghost" onClick={() => void run('status.hold', { key: item.key }, changed)}>
            Hold
          </Button>
          {blocked && (
            <Button
              small
              kind="ghost"
              onClick={() => void run('item.setStatus', { key: item.key, status: blocked.id }, changed)}
            >
              Set {blocked.tracker} to Blocked
            </Button>
          )}
        </div>
      )}
      {reporting && <Report onClose={() => setReporting(false)} send={tell} />}
    </>
  )
}

const ACTS: Record<string, [string, string][]> = {
  stuck: [
    ['Send nudge', 'status.approve'],
    ['Hold', 'status.hold'],
  ],
  unfinished: [
    ['Ask the agent', 'status.ask'],
    ['Mark as blocked on you', 'status.markBlocked'],
  ],
  done: [
    ['Approve', 'status.approve'],
    ['Hold', 'status.hold'],
  ],
}

function SessionStatus({ item, status, changed }: { item: ItemView; status: CatchStatus; changed(): void }) {
  const look = STATES[status.state] ?? { state: 'idle' as const, word: status.state }
  const handled = status.handled !== 'open' && status.state !== 'working'
  return (
    <Box>
      <div class="it-form">
        <div class="f it-wrap">
          <Status state={look.state}>{look.word}</Status>
          <span class="s m">
            {age(status.at, new Date())} ago{status.byAI ? ', by AI' : ''}
          </span>
        </div>
        {status.headline && <p>{status.headline}</p>}
        {status.state === 'blocked' && <Checklist item={item} status={status} changed={changed} />}
        {handled && <p class="s m">{status.handled === 'approved' ? 'Approved.' : 'On hold.'}</p>}
        {!handled && canWrite.value && ACTS[status.state] && (
          <div class="f it-wrap">
            {ACTS[status.state]?.map(([label, id]) => (
              <Button key={id} small onClick={() => void run(id, { key: item.key }, changed)}>
                {label}
              </Button>
            ))}
          </div>
        )}
      </div>
    </Box>
  )
}

function Body({ item, catchUp, changed }: { item: ItemView; catchUp: CatchUp; changed(): void }) {
  const [busy, setBusy] = useState(false)
  const write = async (tail: string) => {
    setBusy(true)
    await post(itemPath(item.key, tail))
    setBusy(false)
    changed()
  }
  const decided = catchUp.recap?.decided.length ? catchUp.recap.decided : catchUp.decided
  return (
    <div class="it-form">
      {catchUp.now && <NowLine item={item} now={catchUp.now} />}
      {catchUp.board.length > 0 && (
        <Rows label="Sub-items" cols="short">
          {catchUp.board.map((r) => (
            <Row
              key={r.key}
              id={`board:${r.key}`}
              to={`item/${r.key}`}
              title={r.title}
              k={r.key}
              state={mark(r.mark).state}
              cells={[<span class="fact">{[r.note, ...r.ships].filter(Boolean).join(', ')}</span>]}
            />
          ))}
        </Rows>
      )}
      {catchUp.pending.length > 0 && (
        <ul class="it-list" aria-label="Pending">
          {catchUp.pending.map((p) => (
            <Point key={p.id ?? p.text} point={p} item={item} changed={changed} />
          ))}
        </ul>
      )}
      <Since catchUp={catchUp} />
      {catchUp.lastWords && (
        <p class="s">
          <b>Your last words</b> “{catchUp.lastWords.text}”{' '}
          <span class="m">
            {WORDS[catchUp.lastWords.kind] ?? 'prompt'} on {catchUp.lastWords.key},{' '}
            {dayTime(catchUp.lastWords.at)}
          </span>
        </p>
      )}
      {decided.length > 0 && <p class="s m">You decided: {decided.map((d) => d.text).join('; ')}</p>}
      {catchUp.status && <SessionStatus item={item} status={catchUp.status} changed={changed} />}
      {canWrite.value && (
        <div class="f it-wrap">
          <Button small kind="ghost" disabled={busy} onClick={() => void write('/catch-up/recap')}>
            {busy ? 'Reading' : 'Summarize'}
          </Button>
          {!catchUp.folded && (
            <Button small kind="ghost" disabled={busy} onClick={() => void write('/seen')}>
              Mark as seen
            </Button>
          )}
        </div>
      )}
    </div>
  )
}

export function Stand({ item }: { item: ItemView }) {
  const read = useCatchUp(item.key)
  const catchUp = read.data.value
  if (!catchUp) return null
  return (
    <Section title="Where it stands">
      <Body item={item} catchUp={catchUp} changed={() => void read.reload()} />
    </Section>
  )
}

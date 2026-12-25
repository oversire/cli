import { useMemo, useRef, useState } from 'preact/hooks'
import { useLooks } from '../../api/looks'
import { canWrite, inOversire } from '../../api/session'
import type { IntakeRow } from '../../api/wire/intake'
import { type Command, type RouteProps, useKeys } from '../../shell/registry'
import { href, navigate } from '../../shell/router'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { Kbd } from '../../ui/Kbd'
import { Link } from '../../ui/Link'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { copy } from '../../ui/LogView'
import { openMenu } from '../../ui/Menu'
import { PageHead } from '../../ui/PageHead'
import { ProjectMark } from '../../ui/ProjectMark'
import { Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import { toast } from '../../ui/toast'
import { Description, Editor, Files } from './Description'
import { enhanceView, intakeItem, intakeList, noEnhance, run, useLive } from './data'
import { MergeDialog, NewItemDialog } from './dialogs'
import {
  beside,
  type Call,
  DECISIONS,
  DELETE_QUESTION,
  type Decision,
  decision,
  declineQuestion,
  deleteCall,
  headline,
  mergeCall,
  nextAfter,
  pathOf,
  SNOOZE,
  subject,
  suggestion,
  todayCount,
  when,
} from './triage'

const HUES = ['var(--sky)', 'var(--org)', 'var(--pur)', 'var(--grn)', 'var(--ver)']

function Mark({ project }: { project: string }) {
  const color = useLooks().data.value?.[project]?.color
  const hue = color ?? HUES[[...project].reduce((n, c) => n + c.charCodeAt(0), 0) % HUES.length] ?? ''
  return <ProjectMark name={project} hue={hue} />
}

export function Intake({ params }: RouteProps) {
  const list = useLive(intakeList())
  const [adding, setAdding] = useState(false)
  const data = list.data.value
  const rows = data?.items ?? []
  return (
    <div class="pg">
      <PageHead
        title={data ? headline(data.total) : 'Intake'}
        answer={
          rows.length
            ? `+${todayCount(rows, new Date())} today. One item at a time.`
            : data && 'New items show here.'
        }
        {...(params.id ? { crumb: [{ to: 'intake', label: 'Intake' }] } : {})}
        actions={<HeadActions rows={rows} onNew={() => setAdding(true)} />}
      />
      <Loaded of={list}>{(d) => <Desk rows={d.items} id={params.id} />}</Loaded>
      {adding && (
        <NewItemDialog
          onClose={() => setAdding(false)}
          onMade={(project, id) => {
            setAdding(false)
            void intakeList().reload()
            navigate(`intake/${project}/${id}`)
          }}
        />
      )}
    </div>
  )
}

function HeadActions({ rows, onNew }: { rows: IntakeRow[]; onNew(): void }) {
  const enhanceAll = async () => {
    for (const project of new Set(rows.map((r) => r.project))) {
      const done = await run({ id: 'intake.triageAll', args: { project } })
      if (done) toast({ title: done.summary, state: 'pass' })
    }
  }
  return (
    <>
      {rows.length > 0 && <LinkButton to="groom">Groom all</LinkButton>}
      {canWrite.value && rows.length > 0 && (
        <Button kind="ghost" onClick={() => void enhanceAll()}>
          Enhance all
        </Button>
      )}
      {canWrite.value && (
        <Button icon="plus" onClick={onNew}>
          New item
        </Button>
      )}
    </>
  )
}

// One item, with the list of all at the side. On a phone, `intake` shows the list first.
function Desk({ rows, id }: { rows: IntakeRow[]; id: string | undefined }) {
  const row = id ? rows.find((r) => r.id === id) : rows[0]
  if (!row) return id ? <Gone /> : <p class="empty">No item waits for a decision.</p>
  const now = Date.now()
  return (
    <div class={id ? 'intake-cols one' : 'intake-cols all'}>
      <Item key={row.id} row={row} rows={rows} />
      <aside>
        <Section title="All" count={rows.length}>
          <Rows label="All intake items">
            {rows.map((r) => (
              <li class={r.id === row.id ? 'row sel' : 'row'} key={r.id}>
                <Link
                  to={pathOf(r)}
                  class="lk"
                  data-fid={r.id}
                  {...(r.id === row.id ? { 'aria-current': 'true' as const } : {})}
                >
                  {r.title}
                </Link>
                <span class="grow" />
                <span class="s m intake-age">{when(r.createdAt, now)}</span>
              </li>
            ))}
          </Rows>
        </Section>
      </aside>
    </div>
  )
}

function Gone() {
  return (
    <p class="empty">
      This item has a decision. <Link to="intake">Show the next one</Link>
    </p>
  )
}

// The decisions of the shown item, with their keys.
function useDecisions(row: IntakeRow, rows: IntakeRow[], edit: () => void) {
  const box = useRef<HTMLElement>(null)
  const [busy, setBusy] = useState(false)
  const [merging, setMerging] = useState(false)

  // Sends a call that takes the item out of the list, and shows the next one.
  const leave = async (call: Call) => {
    const next = nextAfter(rows, row.id)
    setBusy(true)
    const done = await run(call)
    setBusy(false)
    if (!done) return false
    toast({ title: done.summary, state: 'pass' })
    navigate(next ? pathOf(next) : 'intake', { replace: true })
    void intakeList().reload()
    return true
  }

  const decide = async (kind: Decision) => {
    // A hidden item of a narrow window gets no decision from a key.
    if (!canWrite.value || busy || !box.current?.offsetParent) return
    if (kind === 'merge') return setMerging(true)
    if (kind === 'decline' && !(await ask(declineQuestion(row)))) return
    await leave(decision(kind, row))
  }

  const remove = async () => {
    if (await ask(DELETE_QUESTION)) await leave(deleteCall(row))
  }

  const move = (by: 1 | -1) => {
    const to = beside(rows, row.id, by)
    if (to) navigate(pathOf(to), { replace: true })
  }

  const latest = useRef({ decide, move, edit })
  latest.current = { decide, move, edit }
  const commands = useMemo<Command[]>(
    () => [
      ...DECISIONS.map((d) => ({
        id: `intake.${d.id}`,
        title: d.label,
        keys: d.key,
        run: () => void latest.current.decide(d.id),
      })),
      { id: 'intake.next', title: 'Next item', keys: 'j', run: () => latest.current.move(1) },
      { id: 'intake.previous', title: 'Previous item', keys: 'k', run: () => latest.current.move(-1) },
      { id: 'intake.edit', title: 'Edit the item', keys: 'e', run: () => latest.current.edit() },
    ],
    [],
  )
  useKeys(commands)
  return { box, busy, merging, setMerging, leave, decide, remove }
}

function Item({ row, rows }: { row: IntakeRow; rows: IntakeRow[] }) {
  const detail = useLive(intakeItem(row.project, row.id))
  const view = useLive(row.enhance ? enhanceView(subject(row)) : noEnhance())
  const [editing, setEditing] = useState(false)
  const full = detail.data.value?.items[0] ?? row
  const suggested = view.data.value && suggestion(view.data.value)
  const edit = () => {
    if (canWrite.value && full.body !== undefined) setEditing(true)
  }
  const d = useDecisions(row, rows, edit)
  return (
    <article ref={d.box} class="intake-item">
      <Meta row={full} />
      {editing ? (
        <Editor
          row={full}
          onClose={(saved) => {
            setEditing(false)
            if (saved) void detail.reload()
          }}
        />
      ) : (
        <>
          <h2 class="intake-title">{full.title}</h2>
          <div class="txt">
            <Description row={full} />
          </div>
        </>
      )}
      <Files row={full} writable={canWrite.value} onAttached={() => void detail.reload()} />
      {suggested && (
        <div class="box intake-suggest">
          <div class="f">
            <b class="grow">{suggested.title}</b>
            <span class="s m">The AI suggests this</span>
          </div>
          <p class="m">{suggested.reason}</p>
          <div class="f intake-tags">
            {suggested.tags.map((t) => (
              <span class="tag" key={t}>
                {t}
              </span>
            ))}
            <span class="grow" />
            <Link to={`intake/enhance/${encodeURIComponent(subject(row))}`}>Review the changes</Link>
          </div>
        </div>
      )}
      {canWrite.value && (
        <Decisions
          main={suggested?.decide ?? 'accept'}
          row={full}
          busy={d.busy}
          decide={d.decide}
          leave={d.leave}
        />
      )}
      <More row={full} enhance={view.data.value?.session?.id} edit={edit} d={d} />
      {d.merging && (
        <MergeDialog
          row={full}
          like={suggested?.duplicate}
          onClose={() => d.setMerging(false)}
          onPick={(key) => {
            d.setMerging(false)
            void d.leave(mergeCall(row, key))
          }}
        />
      )}
    </article>
  )
}

function Meta({ row }: { row: IntakeRow }) {
  const copyText = (text: string) =>
    copy(text).then(
      () => toast({ title: 'Copied', state: 'pass' }),
      (err: Error) => toast({ title: err.message, state: 'fail' }),
    )
  const facts = [when(row.createdAt, Date.now()), row.author, row.source, row.priority].filter(Boolean)
  return (
    <div class="f s m intake-meta">
      <Mark project={row.project} />
      {row.key && <span class="k">{row.key}</span>}
      <span>{facts.join(' · ')}</span>
      <span class="grow" />
      {row.key && (
        <Button small kind="ghost" onClick={() => void copyText(row.key ?? '')}>
          Copy key
        </Button>
      )}
      <Button small kind="ghost" onClick={() => void copyText(location.origin + href(pathOf(row)))}>
        Copy link
      </Button>
    </div>
  )
}

type DecisionsProps = {
  main: Decision
  row: IntakeRow
  busy: boolean
  decide(kind: Decision): Promise<unknown>
  leave(call: Call): Promise<unknown>
}

function Decisions({ main, row, busy, decide, leave }: DecisionsProps) {
  const snooze = (at: HTMLElement) =>
    openMenu(
      at,
      SNOOZE.map((s) => ({ label: s.label, run: () => void leave(decision('snooze', row, s.days)) })),
    )
  return (
    <div class="f intake-decide">
      {DECISIONS.map((d) => (
        <Button
          key={d.id}
          kind={d.id === main ? 'main' : d.id === 'queue' || d.id === 'snooze' ? 'ghost' : 'default'}
          disabled={busy}
          {...(d.id === 'snooze' ? { 'aria-haspopup': 'menu' as const } : {})}
          onClick={(e) => (d.id === 'snooze' ? snooze(e.currentTarget) : void decide(d.id))}
        >
          {d.label}
          <Kbd>{d.key.toUpperCase()}</Kbd>
        </Button>
      ))}
    </div>
  )
}

type MoreProps = {
  row: IntakeRow
  enhance: string | undefined // the session of the Enhance
  edit(): void
  d: ReturnType<typeof useDecisions>
}

// The actions that are not a decision.
function More({ row, enhance, edit, d }: MoreProps) {
  // Plan is a talk about a work item: the accept goes first.
  const plan = async () => {
    const key = row.key ?? ''
    if (!(await d.leave(decision('accept', row)))) return
    const done = await run({ id: 'session.plan', args: { keys: [key] } })
    if (!done) return
    toast({
      title: done.summary,
      state: 'pass',
      actions: [{ label: 'Open item', run: () => navigate(`item/${key}`) }],
    })
  }
  return (
    <div class="f intake-more">
      <EnhanceState row={row} session={enhance} />
      {canWrite.value && row.key && (
        <Button small kind="ghost" disabled={d.busy} onClick={() => void plan()}>
          Plan session
        </Button>
      )}
      {row.session && (
        <LinkButton small kind="ghost" to={`session/${encodeURIComponent(row.session)}`}>
          Open session
        </LinkButton>
      )}
      {row.url && !inOversire(row.url) && (
        <a class="btn ghost sm" href={row.url} target="_blank" rel="noopener noreferrer">
          Open in {row.tracker}
        </a>
      )}
      {canWrite.value && (
        <>
          <Button small kind="ghost" onClick={edit}>
            Edit
            <Kbd>E</Kbd>
          </Button>
          <Button small kind="risk" disabled={d.busy} onClick={() => void d.remove()}>
            Delete
          </Button>
        </>
      )}
    </div>
  )
}

function EnhanceState({ row, session }: { row: IntakeRow; session: string | undefined }) {
  const review = `intake/enhance/${encodeURIComponent(subject(row))}`
  const start = async () => {
    const done = await run({ id: 'enhance.start', args: { project: row.project, item: row.id } })
    if (!done) return
    toast({ title: done.summary, state: 'pass' })
    void intakeList().reload()
  }
  if (row.enhance === 'running')
    return (
      <>
        <Status state="run">Enhance runs</Status>
        {session && <Link to={`session/${encodeURIComponent(session)}`}>Session</Link>}
        <Link to={review}>Look</Link>
      </>
    )
  if (row.enhance === 'ready')
    return (
      <LinkButton small to={review}>
        Review Enhance
      </LinkButton>
    )
  return (
    <>
      {row.enhance === 'failed' && (
        <>
          <Status state="fail">Enhance failed</Status>
          <Link to={review}>Look</Link>
        </>
      )}
      {row.enhance === 'applied' && <Status state="pass">Enhanced</Status>}
      {canWrite.value && (
        <Button small kind="ghost" onClick={() => void start()}>
          Enhance
        </Button>
      )}
    </>
  )
}

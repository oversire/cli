// The Groom page: the start, the run, the review and the apply of one project.
import { useState } from 'preact/hooks'
import { canWrite } from '../../api/session'
import type { GroomProposal, GroomReview, GroomView } from '../../api/wire/groom'
import type { RouteProps } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { Checkbox } from '../../ui/Checkbox'
import { Field } from '../../ui/Field'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Markdown } from '../../ui/Markdown'
import { Options } from '../../ui/Options'
import { PageHead } from '../../ui/PageHead'
import { Select } from '../../ui/Select'
import { Status } from '../../ui/Status'
import { TextArea } from '../../ui/TextArea'
import { toast } from '../../ui/toast'
import { groomView, openItems, projects, run, useLive } from './data'
import {
  applyCall,
  changes,
  closed,
  failedText,
  GROUPS,
  headline,
  lineID,
  type Pending,
  relationText,
  splitLines,
  sureLines,
  toEnhance,
  workTime,
} from './groomModel'

const CRUMB = [{ to: 'intake', label: 'Intake' }]

export function Groom({ query }: RouteProps) {
  const all = useLive(projects())
  const list = all.data.value?.projects ?? []
  const project = query.get('project') ?? (list.find((p) => p.state) ?? list.find((p) => p.intake))?.key
  if (project) return <Project key={project} project={project} list={list} />
  return (
    <div class="pg intake-groom">
      <PageHead title="Groom" crumb={CRUMB} />
      <Loaded of={all}>{() => <p class="empty">No project has an intake.</p>}</Loaded>
    </div>
  )
}

type Applied = Pending & { written: string[]; failed: Record<string, string> }

// The apply of a review. The lines stay here: the daemon removes a written review.
function useApply(project: string, reload: () => void) {
  const [applied, setApplied] = useState<Applied>()
  const [pending, setPending] = useState<Pending>()
  const [busy, setBusy] = useState(false)

  const send = async (next: Pending) => {
    setPending(next)
    setBusy(true)
    const done = await run(applyCall(project, next))
    setBusy(false)
    reload()
    if (!done) return
    const { outcome } = done.data as {
      outcome: { written: string[]; failed: Record<string, string>; vague: string[] }
    }
    setPending(undefined)
    setApplied({ ...next, written: outcome.written, failed: outcome.failed })
    toast({ title: done.summary, state: 'pass' })
    if (next.enhance) await enhance(project, toEnhance(outcome.vague, next.lines))
  }
  return { applied, pending, busy, send, clear: () => setApplied(undefined) }
}

async function enhance(project: string, keys: string[]): Promise<void> {
  for (const item of keys) await run({ id: 'enhance.start', args: { project, item } })
}

type ProjectProps = { project: string; list: GroomView['projects'] }

function Project({ project, list }: ProjectProps) {
  const read = useLive(groomView({ project }))
  const view = read.data.value
  const apply = useApply(project, () => void read.reload())
  const review = view?.review
  const lines = review?.result && !apply.applied && !apply.pending ? splitLines(review) : undefined
  // The checks belong to one review.
  const [picked, setPicked] = useState<{ at: string; ids: ReadonlySet<string> }>()
  const checked = picked && picked.at === review?.at ? picked.ids : sureLines(lines?.changes ?? [])
  const chosen = lines?.changes.filter((p) => checked.has(lineID(p))) ?? []
  const check = (ids: string[], on: boolean) => {
    const next = new Set(checked)
    for (const id of ids) {
      if (on) next.add(id)
      else next.delete(id)
    }
    setPicked({ at: review?.at ?? '', ids: next })
  }
  const doIt = (withEnhance: boolean) => {
    if (review) void apply.send({ review, lines: chosen, enhance: withEnhance, begin: true })
  }

  return (
    <div class="pg intake-groom">
      <PageHead
        title={lines ? headline(lines.changes.length) : 'Groom'}
        {...(lines
          ? { answer: 'An agent read the intake and the code. Nothing changes before you apply.' }
          : {})}
        crumb={CRUMB}
        actions={
          <>
            {list.length > 1 && (
              <Select
                aria-label="Project"
                value={project}
                options={list.map((p) => ({ value: p.key, label: p.name }))}
                onChange={(e) => setQuery({ project: e.currentTarget.value })}
              />
            )}
            {lines && canWrite.value && (
              <Button kind="main" disabled={apply.busy || !chosen.length} onClick={() => doIt(false)}>
                Do {changes(chosen.length)}
              </Button>
            )}
            {lines && canWrite.value && lines.vague.length > 0 && (
              <Button disabled={apply.busy} onClick={() => doIt(true)}>
                Apply, then Enhance {lines.vague.length} vague
              </Button>
            )}
          </>
        }
      />
      <Loaded of={read}>
        {(v) => (
          <Body
            view={v}
            project={project}
            apply={apply}
            checked={checked}
            check={check}
            reload={read.reload}
          />
        )}
      </Loaded>
      {view?.last && !apply.pending && canWrite.value && (
        <Undo
          project={project}
          last={view.last}
          done={() => {
            apply.clear()
            void read.reload()
          }}
        />
      )}
    </div>
  )
}

type BodyProps = {
  view: GroomView
  project: string
  apply: ReturnType<typeof useApply>
  checked: ReadonlySet<string>
  check(ids: string[], on: boolean): void
  reload(): Promise<void>
}

function Body({ view, project, apply, checked, check, reload }: BodyProps) {
  if (apply.pending) return <Waiting pending={apply.pending} apply={apply} />
  if (apply.applied) return <Result project={project} applied={apply.applied} apply={apply} />
  const review = view.review
  if (review?.state === 'running') return <Running review={review} view={view} />
  if (review?.result)
    return <Review review={review} project={project} checked={checked} check={check} reload={reload} />
  return (
    <>
      {review?.state === 'failed' && <Failed review={review} project={project} reload={reload} />}
      <Start view={view} project={project} reload={reload} />
    </>
  )
}

function AskAgain({ project, reload }: { project: string; reload(): Promise<void> }) {
  const again = async () => {
    if (await run({ id: 'groom.askAgain', args: { project } })) void reload()
  }
  if (!canWrite.value) return null
  return (
    <Button kind="ghost" onClick={() => void again()}>
      Ask again
    </Button>
  )
}

type FailedProps = { review: GroomReview; project: string; reload(): Promise<void> }

function Failed({ review, project, reload }: FailedProps) {
  return (
    <>
      <p>
        <Status state="fail">Failed</Status> {review.error}
      </p>
      {review.reply && <pre class="intake-reply">{review.reply}</pre>}
      <div class="f">
        <AskAgain project={project} reload={reload} />
      </div>
    </>
  )
}

function Running({ review, view }: { review: GroomReview; view: GroomView }) {
  const session = view.session
  return (
    <>
      <p>
        <Status state="run">Groom runs</Status> {workTime(review, Date.now())} of work.
      </p>
      <div class="f">
        {session && <Link to={`session/${encodeURIComponent(session.id)}`}>Open the session</Link>}
        {session?.question && (
          <Link to={`needs/${encodeURIComponent(session.question)}`}>Answer the question</Link>
        )}
      </div>
    </>
  )
}

const STALE = [7, 14, 30]

function Start({ view, project, reload }: { view: GroomView; project: string; reload(): Promise<void> }) {
  const [intakeOnly, setIntakeOnly] = useState(false)
  const [label, setLabel] = useState('')
  const [stale, setStale] = useState(true)
  const [days, setDays] = useState(14)
  const [note, setNote] = useState('')
  const [busy, setBusy] = useState(false)
  const counts = useLive(
    groomView({ project, ...(intakeOnly ? { intakeOnly } : {}), ...(label ? { label } : {}) }),
  )
  const scope = counts.data.value?.scope

  const start = async () => {
    setBusy(true)
    const done = await run({
      id: 'groom.start',
      args: {
        project,
        staleDays: stale ? days : 0,
        ...(intakeOnly ? { intakeOnly } : {}),
        ...(label && !intakeOnly ? { label } : {}),
        ...(note.trim() ? { note: note.trim() } : {}),
      },
    })
    setBusy(false)
    if (done) void reload()
  }

  return (
    <form
      class="intake-edit intake-start"
      onSubmit={(e) => {
        e.preventDefault()
        void start()
      }}
    >
      <p class="m">
        An agent reads the items in the scope and the code of the project. It asks you what the code cannot
        tell. Nothing goes to the tracker before you click Apply.
      </p>
      <Options
        label="Scope"
        value={intakeOnly ? 'intake' : 'all'}
        options={[
          {
            value: 'all',
            label: 'Intake and backlog',
            hint: 'Finds a new note that repeats an old item.',
          },
          { value: 'intake', label: 'Intake only' },
        ]}
        onChange={(v) => setIntakeOnly(v === 'intake')}
      />
      {!intakeOnly && view.labels.length > 0 && (
        <Field label="Backlog items" hint="Only the backlog items with this label. The intake has all items.">
          <Select
            value={label}
            options={[
              { value: '', label: 'All backlog items' },
              ...view.labels.map((l) => ({ value: l, label: l })),
            ]}
            onChange={(e) => setLabel(e.currentTarget.value)}
          />
        </Field>
      )}
      <div class="f intake-stale">
        <Checkbox label="Check items older than" checked={stale} onChange={setStale} />
        <Select
          aria-label="Age in days"
          value={String(days)}
          options={STALE.map((d) => ({ value: String(d), label: `${d} d` }))}
          onChange={(e) => setDays(Number(e.currentTarget.value))}
        />
      </div>
      <p class="s m">Reads git log, the PRs that name the key, and the code that the item names.</p>
      <Field label="Note" hint="More text for the prompt">
        <TextArea rows={3} value={note} onInput={(e) => setNote(e.currentTarget.value)} />
      </Field>
      <Counts scope={scope} />
      {canWrite.value && (
        <div class="f">
          <Button kind="main" type="submit" disabled={busy || (scope?.intake === 0 && scope.backlog === 0)}>
            Start Groom
          </Button>
        </div>
      )}
    </form>
  )
}

function Counts({ scope }: { scope: GroomView['scope'] }) {
  if (!scope) return <p class="s m">Counting the items</p>
  if (!scope.intake && !scope.backlog) return <p class="m">No open item is in the scope.</p>
  return (
    <div>
      <p>
        {scope.intake} intake + {scope.backlog} backlog
        {scope.intake + scope.backlog > scope.max && ` · Groom reads at most ${scope.max} items`}
      </p>
      {scope.skipped.length > 0 && <Skipped keys={scope.skipped} />}
    </div>
  )
}

function Skipped({ keys }: { keys: string[] }) {
  return (
    <p class="s m">
      {keys.length === 1 ? '1 item has' : `${keys.length} items have`} a live session, a lane or a started
      state. Groom does not change them.
    </p>
  )
}

type ReviewProps = {
  review: GroomReview
  project: string
  checked: ReadonlySet<string>
  check(ids: string[], on: boolean): void
  reload(): Promise<void>
}

// The titles of the keys: the loaded items, and the intake items of the review.
function useTitles(project: string, review: GroomReview) {
  const items = useLive(openItems(project)).data.value?.items ?? []
  return (key: string): string =>
    items.find((i) => i.key === key)?.title ??
    (review.intake[key] as { name?: string } | undefined)?.name ??
    ''
}

function Review({ review, project, checked, check, reload }: ReviewProps) {
  const title = useTitles(project, review)
  const { changes: lines, vague } = splitLines(review)
  const chosen = lines.filter((p) => checked.has(lineID(p)))
  return (
    <>
      {lines.length === 0 && (
        <p class="empty">Groom found nothing to merge or close. The items stay as they are.</p>
      )}
      {chosen.length > 0 && (
        <p class="s m">
          {review.open} → {review.open - closed(chosen)} open items after Apply
        </p>
      )}
      {GROUPS.map((g) => {
        const own = lines.filter((p) => p.kind === g.kind)
        if (!own.length) return null
        const ids = own.map(lineID)
        return (
          <section key={g.kind} class="intake-group">
            <Checkbox
              label={`${g.mark} ${g.title} (${own.length})`}
              checked={ids.every((id) => checked.has(id))}
              onChange={(on) => check(ids, on)}
            />
            <p class="s m">{g.note}</p>
            <ul>
              {own.map((p) => (
                <Line
                  key={lineID(p)}
                  line={p}
                  title={title}
                  checked={checked.has(lineID(p))}
                  onChange={(on) => check([lineID(p)], on)}
                />
              ))}
            </ul>
          </section>
        )
      })}
      <Vague lines={vague} title={title} />
      {review.result?.findings?.map((f) => (
        <p class="m" key={f}>
          {f}
        </p>
      ))}
      {review.skipped.length > 0 && <Skipped keys={review.skipped} />}
      {chosen.length > 0 && <Writes lines={chosen} vague={vague.length > 0} />}
      <div class="f">
        <AskAgain project={project} reload={reload} />
      </div>
    </>
  )
}

function Writes({ lines, vague }: { lines: GroomProposal[]; vague: boolean }) {
  return (
    <div class="box">
      <b>What Apply writes</b>
      <ul>
        {GROUPS.filter((g) => lines.some((p) => p.kind === g.kind)).map((g) => (
          <li key={g.kind}>
            {g.title}: {g.writes}
          </li>
        ))}
        {vague && <li>Vague: nothing. Enhance starts on these items.</li>}
      </ul>
    </div>
  )
}

type Title = (key: string) => string

function Vague({ lines, title }: { lines: GroomProposal[]; title: Title }) {
  if (!lines.length) return null
  return (
    <section class="intake-group">
      <b>✦ Kept as vague ({lines.length})</b>
      <p class="s m">The items stay. They can get Enhance after Apply.</p>
      <ul>
        {lines.map((p) => (
          <li key={lineID(p)}>
            <Keys keys={p.keys} title={title} />
            <p class="s m">{p.reason}</p>
          </li>
        ))}
      </ul>
    </section>
  )
}

function Keys({ keys, title }: { keys: string[]; title: Title }) {
  return (
    <>
      {keys.map((k) => (
        <div class="f" key={k}>
          <span class="cut">{title(k)}</span>
          <span class="k">{k}</span>
        </div>
      ))}
    </>
  )
}

type LineProps = { line: GroomProposal; title: Title; checked: boolean; onChange(on: boolean): void }

function Line({ line, title, checked, onChange }: LineProps) {
  return (
    <li>
      <Checkbox
        label={`${line.keys.join(', ')} · ${line.confidence}`}
        checked={checked}
        onChange={onChange}
      />
      <div class="intake-line">
        <LineKeys line={line} title={title} />
        <p class="m">{line.reason}</p>
        {line.evidence?.slice(0, 4).map((e) => (
          <p class="s m" key={e}>
            {e}
          </p>
        ))}
        {line.kind === 'merge' && line.description && (
          <details>
            <summary>New description</summary>
            <div class="txt">
              <Markdown text={line.description} />
            </div>
          </details>
        )}
      </div>
    </li>
  )
}

function LineKeys({ line, title }: { line: GroomProposal; title: Title }) {
  if (line.kind === 'merge') {
    const others = line.keys.filter((k) => k !== line.keep)
    return (
      <>
        <b class="s">Keeps</b>
        <Keys keys={[line.keep ?? '']} title={title} />
        <b class="s">Merges</b>
        <Keys keys={others} title={title} />
      </>
    )
  }
  return (
    <>
      <Keys keys={line.keys} title={title} />
      {line.kind === 'fold' && (
        <p class="s">
          A sub-item of {line.parent}: {title(line.parent ?? '')}. It stays open.
        </p>
      )}
      {line.kind === 'relate' && <p class="s">{relationText(line)}</p>}
    </>
  )
}

type Apply = ReturnType<typeof useApply>

// The apply runs, or its call got no answer.
function Waiting({ pending, apply }: { pending: Pending; apply: Apply }) {
  if (apply.busy) return <Status state="run">Groom writes {changes(pending.lines.length)}</Status>
  return (
    <>
      <p>
        <Status state="warn">No answer</Status> The write can still run. Try again writes only what is not
        there.
      </p>
      <div class="f">
        <Button kind="main" onClick={() => void apply.send(pending)}>
          Try again
        </Button>
      </div>
    </>
  )
}

type ResultProps = { project: string; applied: Applied; apply: Apply }

function Result({ project, applied, apply }: ResultProps) {
  const title = useTitles(project, applied.review)
  const failed = applied.lines.filter((p) => applied.failed[lineID(p)])
  return (
    <>
      <p>
        <Status state={failed.length ? 'warn' : 'pass'}>
          Groom wrote {applied.written.length} of {changes(applied.lines.length)}.
        </Status>
      </p>
      <ul>
        {failed.map((p) => (
          <li key={lineID(p)}>
            {p.keys.join(', ')}: {failedText(p, applied.failed[lineID(p)] ?? '')}
          </li>
        ))}
      </ul>
      {failed.length > 0 && canWrite.value && (
        <div class="f">
          <Button
            disabled={apply.busy}
            onClick={() => void apply.send({ ...applied, lines: failed, enhance: false, begin: false })}
          >
            Try again
          </Button>
        </div>
      )}
      <Vague lines={splitLines(applied.review).vague} title={title} />
    </>
  )
}

type UndoProps = { project: string; last: NonNullable<GroomView['last']>; done(): void }

function Undo({ project, last, done }: UndoProps) {
  const undo = async () => {
    const stay = last.changed.length
      ? ` These items changed after Groom and stay: ${last.changed.join(', ')}.`
      : ''
    const yes = await ask({
      title: 'Undo last Groom?',
      body: `"Undo last Groom" puts back the states and descriptions that Groom changed, while no other change came after it. The comments stay.${stay}`,
      yes: 'Undo',
      risk: true,
    })
    if (!yes) return
    const answer = await run({ id: 'groom.undo', args: { project } })
    if (!answer) return
    toast({ title: answer.summary, state: 'pass' })
    done()
  }
  return (
    <div class="f">
      <Button kind="ghost" onClick={() => void undo()}>
        Undo last Groom
      </Button>
    </div>
  )
}

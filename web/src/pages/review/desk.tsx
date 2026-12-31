// The code desk: the tab "Changes" of an item.
import type { ComponentChildren } from 'preact'
import { useEffect, useMemo, useRef, useState } from 'preact/hooks'
import { errorText } from '../../api/client'
import { canWrite, session } from '../../api/session'
import type { ReviewDetail, ReviewFile, ReviewsPage } from '../../api/wire/review'
import { reviewGroup, reviewView } from '../../shell/prefs'
import { type Command, type RouteProps, useKeys } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import { toast } from '../../ui/toast'
import { ReviewClient, useDetail, useLinks, useReviews } from './api'
import { DiffView, type Draft, type Landing } from './diff'
import { FileList } from './files'
import { Landed } from './landed'
import { MergeDialog, requestFix } from './merge'
import {
  codeAnchor,
  count,
  deskAnswer,
  deskPath,
  type Filter,
  fileComments,
  fileID,
  fileLink,
  filterFiles,
  findReview,
  mainAction,
  ownerOf,
  pendingComments,
  placeLabel,
  rowMark,
  type Target,
} from './model'
import { Note, Rounds } from './notes'
import { ArborLink } from './parts'
import { SubmitDialog } from './submit'
import { stepFiles } from './tree'
import './review.css'

export function ChangesTab({ params, query }: RouteProps) {
  const key = (params.key ?? '').toUpperCase()
  const machine = query.get('machine') ?? undefined
  const reviews = useReviews(true)
  return (
    <Loaded of={reviews}>
      {(page) => (
        <CodeDesk key={`${machine}:${key}`} page={page} reviewKey={key} machine={machine} query={query} />
      )}
    </Loaded>
  )
}

type CodeProps = {
  page: ReviewsPage
  reviewKey: string
  machine: string | undefined
  query: URLSearchParams
}

function CodeDesk({ page, reviewKey, machine, query }: CodeProps) {
  // The place of the review stays the same while the desk is open: a merge must not empty the desk.
  const [target] = useState(() => findReview(page, reviewKey, machine))
  const { others } = findReview(page, reviewKey, target.machine)
  const detail = useDetail({ key: reviewKey, kind: 'code', machine: target.machine, fold: target.fold })
  const error = detail.error.value
  if (!detail.data.value && error?.status === 404)
    return <NoReview page={page} reviewKey={reviewKey} why={error.message} />
  return (
    <Loaded of={detail}>
      {(d) => (
        <>
          {page.machines?.map(
            (m) =>
              m.error && (
                <p key={m.machine} class="note">
                  <Status state="warn">{m.machine} does not answer</Status>
                  <span class="grow">{m.error}</span>
                </p>
              ),
          )}
          <Desk
            detail={d}
            target={target}
            others={others}
            query={query}
            reload={() => void detail.reload()}
          />
        </>
      )}
    </Loaded>
  )
}

function NoReview({ page, reviewKey, why }: { page: ReviewsPage; reviewKey: string; why: string }) {
  const plan = page.reviews.find((r) => r.kind === 'plan' && r.key === reviewKey)
  return (
    <div class="empty">
      <p>No change to review.</p>
      <p class="s">{why}</p>
      {plan && (
        <p>
          <Link to={deskPath(plan)}>Review the plan of {reviewKey}</Link>
        </p>
      )}
    </div>
  )
}

type DeskProps = {
  detail: ReviewDetail
  target: Target
  others: string[]
  query: URLSearchParams
  reload(): void
}

function Head({
  detail,
  target,
  others,
  refusal,
  children,
}: Pick<DeskProps, 'detail' | 'target' | 'others'> & {
  refusal: string | undefined
  children: ComponentChildren // the buttons
}) {
  const s = detail.summary
  const mark = s.state === 'merged' ? undefined : rowMark(s)
  return (
    <div class="rv-head">
      <p class="f rv-wrap">
        {mark && <Status state={mark.state}>{mark.word}</Status>}
        <span>{deskAnswer(detail)}</span>
      </p>
      {target.machine && target.machine !== session.value?.machine && <p class="s m">On {target.machine}.</p>}
      {others.map((m) => (
        <p key={m} class="s">
          <Link to={deskPath({ kind: 'code', key: s.key, machine: m })}>
            {s.key} is also on {m}
          </Link>
        </p>
      ))}
      {s.note && <p class="s m">{s.note}</p>}
      {refusal && <p class="s m">{refusal}</p>}
      <div class="f rv-wrap rv-acts">{children}</div>
    </div>
  )
}

type ActionsProps = {
  detail: ReviewDetail
  client: ReviewClient
  open(dialog: 'submit' | 'merge'): void
}

// The buttons of the head. One of them is the main one.
function Actions({ detail, client, open }: ActionsProps) {
  const { key, state, mode, approval, parts } = detail.summary
  const action = mainAction(detail, canWrite.value)
  if (!canWrite.value || state === 'merged') return null
  const notes = pendingComments(detail.comments).length
  const approved = parts ? parts.filter((p) => p.approval).map((p) => p.key) : approval ? [key] : []
  const fix = () => void requestFix(client, key)
  return (
    <>
      {action === 'notes' && (
        <Button kind="main" onClick={() => open('submit')}>
          Send {count(notes, 'note')}
        </Button>
      )}
      {action === 'merge' && (
        <Button kind="main" icon="merge" onClick={() => open('merge')}>
          Merge
        </Button>
      )}
      {action === 'fix' && (
        <Button kind="main" onClick={fix}>
          Fix the conflict
        </Button>
      )}
      {action !== 'notes' && <Button onClick={() => open('submit')}>Submit review</Button>}
      {action === 'notes' && mode !== 'pr' && <Button onClick={() => open('merge')}>Merge</Button>}
      {action !== 'fix' && state === 'conflict' && <Button onClick={fix}>Ask an agent to fix it</Button>}
      {approved.map((k) => (
        <Button
          key={k}
          kind="ghost"
          onClick={() =>
            void client
              .unapprove(k)
              .catch((err) => toast({ title: 'The approval stays', body: errorText(err), state: 'fail' }))
          }
        >
          {parts ? `Remove approval of ${k}` : 'Remove approval'}
        </Button>
      ))}
    </>
  )
}

function Pending({
  detail,
  client,
  show,
}: {
  detail: ReviewDetail
  client: ReviewClient
  show(id: string): void
}) {
  const notes = pendingComments(detail.comments)
  if (!notes.length) return null
  return (
    <Section title="Notes not sent" count={notes.length}>
      <div class="rv-pending">
        {notes.map((c) => {
          const a = codeAnchor(c)
          return (
            <Note
              key={c.id}
              note={c}
              client={canWrite.value ? client : undefined}
              place={
                a && (
                  <button type="button" class="rv-place" onClick={() => show(`${c.key}:${a.repo}/${a.path}`)}>
                    {detail.summary.parts ? `${c.key} · ` : ''}
                    {placeLabel(c)}
                  </button>
                )
              }
            />
          )
        })}
      </div>
    </Section>
  )
}

function PullRequests({ detail }: { detail: ReviewDetail }) {
  const prs = detail.summary.prs ?? []
  if (!prs.length) return null
  return (
    <ul class="rv-wrap rv-links" aria-label="Pull requests">
      {prs.map((p) => (
        <li key={p.url}>
          <a href={p.url} target="_blank" rel="noopener noreferrer">
            {p.repo} #{p.number}
          </a>{' '}
          <span class="s m">{p.state}</span>
        </li>
      ))}
    </ul>
  )
}

type DialogName = 'submit' | 'merge' | undefined

// "?merge=1" opens the merge dialog. It never starts the merge.
function useDialog(query: URLSearchParams): [DialogName, (dialog: DialogName) => void] {
  const asked = query.get('merge') === '1'
  const [dialog, setDialog] = useState<DialogName>(asked ? 'merge' : undefined)
  useEffect(() => {
    if (asked) setDialog('merge')
  }, [asked])
  const open = (next: DialogName) => {
    setDialog(next)
    if (!next) setQuery({ merge: undefined })
  }
  return [dialog, open]
}

type DialogsProps = {
  detail: ReviewDetail
  client: ReviewClient
  dialog: DialogName
  open(dialog: DialogName): void
}

function Dialogs({ detail, client, dialog, open }: DialogsProps) {
  const { mode, machine } = detail.summary
  const close = () => open(undefined)
  if (!canWrite.value) return null
  if (dialog === 'submit') {
    const merge = mode === 'pr' ? undefined : () => open('merge')
    return <SubmitDialog detail={detail} client={client} onClose={close} onApproved={merge} />
  }
  if (dialog !== 'merge' || mode === 'pr') return null
  return <MergeDialog detail={detail} client={client} machine={machine} onClose={close} />
}

function Desk({ detail, target, others, query, reload }: DeskProps) {
  const { summary, files, comments } = detail
  const machine = target.machine
  const links = useLinks(summary.key, machine).data.value
  const client = useMemo(() => new ReviewClient(machine, reload), [machine])
  const filter: Filter = {
    search: query.get('q') ?? '',
    repo: query.get('repo') ?? '',
    hide: new Set(query.get('hide')?.split(',')),
  }
  const whole = query.get('whole') === '1'
  const full = query.get('full') === '1' // the shell then hides the sidebar
  const wanted = query.get('file')
  // "?focus=<sub-item>" opens the first file of that part: the link of "oversire review ready".
  const focus = query.get('focus')?.toUpperCase()
  const file =
    files.find((f) => fileID(f, summary.key) === wanted) ??
    files.find((f) => ownerOf(f, summary.key) === focus) ??
    files[0]
  const id = file && fileID(file, summary.key)
  const land = useRef<Landing>(undefined)
  const show = (next: string) => setQuery({ file: next, whole: undefined })
  const [drafts, setDrafts] = useState<Record<string, Draft | undefined>>({})
  const [dialog, setDialog] = useDialog(query)

  // Steps in the order of the list.
  const stepFile = (by: 1 | -1, landing: Landing) => {
    const view = { list: reviewView.value === 'list', byRepo: reviewGroup.value === 'repo' }
    const order = stepFiles(filterFiles(files, filter), summary, view)
    const next = order[order.findIndex((f) => fileID(f, summary.key) === id) + by]
    if (!next) return announce(by > 0 ? 'This is the last file' : 'This is the first file')
    land.current = landing
    show(fileID(next, summary.key))
  }
  const act = useRef(stepFile)
  act.current = stepFile
  const commands = useMemo<Command[]>(
    () => [
      { id: 'review.file.next', title: 'Next file', keys: ']', run: () => act.current(1, 0) },
      { id: 'review.file.previous', title: 'Previous file', keys: '[', run: () => act.current(-1, 0) },
      {
        id: 'review.full',
        title: full ? 'Leave the full window' : 'Fill the window with the changes',
        icon: full ? 'min' : 'max',
        keys: full ? 'f Escape' : 'f',
        run: () => setQuery({ full: full ? undefined : '1' }),
      },
    ],
    [full],
  )
  useKeys(commands)

  const viewed = (f: ReviewFile, on: boolean) =>
    client
      .viewed(ownerOf(f, summary.key), { repo: f.repo, path: f.path, viewed: on })
      .catch((err) => toast({ title: 'The mark is not saved', body: errorText(err), state: 'fail' }))

  const writes = canWrite.value && summary.state !== 'merged'
  return (
    <div class="rv rv-desk">
      <Head detail={detail} target={target} others={others} refusal={links?.refusal}>
        <Actions detail={detail} client={client} open={setDialog} />
        {links?.changes.map((c) => (
          <ArborLink
            key={c.url}
            url={c.url}
            label={links.changes.length > 1 ? `Open ${c.title} in Arbor` : 'Open all in Arbor'}
          />
        ))}
      </Head>
      <PullRequests detail={detail} />
      <Landed detail={detail} machine={machine} links={links?.landed ?? []} />
      <Rounds rounds={detail.rounds} />
      <Pending detail={detail} client={client} show={show} />
      {!file && <p class="empty">No changed files.</p>}
      {file && (
        <div class="rv-grid">
          <FileList
            files={files}
            comments={comments}
            summary={summary}
            current={id}
            filter={filter}
            readable={writes}
            onPick={show}
          />
          <DiffView
            key={id}
            reviewKey={ownerOf(file, summary.key)}
            file={file}
            machine={machine}
            link={fileLink(links?.files ?? [], file, summary.key)}
            whole={whole}
            full={full}
            land={land}
            onStep={(by) => stepFile(by, by)}
            onViewed={writes ? (on) => void viewed(file, on) : undefined}
            comments={fileComments(comments, file, summary.key)}
            client={writes ? client : undefined}
            draft={id ? drafts[id] : undefined}
            setDraft={(draft) => id && setDrafts((all) => ({ ...all, [id]: draft }))}
          />
        </div>
      )}
      <Dialogs detail={detail} client={client} dialog={dialog} open={setDialog} />
    </div>
  )
}

// The code desk: the tab "Changes" of an item.
import { useMemo, useRef, useState } from 'preact/hooks'
import { errorText } from '../../api/client'
import { canWrite, session } from '../../api/session'
import type { ReviewDetail, ReviewFile, ReviewsPage } from '../../api/wire/review'
import { type Command, type RouteProps, useKeys } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { announce } from '../../ui/announce'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Status } from '../../ui/Status'
import { toast } from '../../ui/toast'
import { ReviewClient, useDetail, useLinks, useReviews } from './api'
import { DiffView, type Landing } from './diff'
import { FileList } from './files'
import {
  deskAnswer,
  deskPath,
  fileGroups,
  fileID,
  fileLink,
  filterFiles,
  findReview,
  ownerOf,
  rowMark,
  type Target,
} from './model'
import { ArborLink } from './parts'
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
        <Desk detail={d} target={target} others={others} query={query} reload={() => void detail.reload()} />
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
}: Pick<DeskProps, 'detail' | 'target' | 'others'> & { refusal: string | undefined }) {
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
    </div>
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

function Desk({ detail, target, others, query, reload }: DeskProps) {
  const { summary, files, comments } = detail
  const machine = target.machine
  const links = useLinks(summary.key, machine).data.value
  const client = useMemo(() => new ReviewClient(machine, reload), [machine])
  const search = query.get('q') ?? ''
  const repo = query.get('repo') ?? ''
  const full = query.get('full') === '1'
  const wanted = query.get('file')
  const file = files.find((f) => fileID(f, summary.key) === wanted) ?? files[0]
  const id = file && fileID(file, summary.key)
  const land = useRef<Landing>(undefined)
  const show = (next: string) => setQuery({ file: next, full: undefined })

  // Steps in the order of the list.
  const stepFile = (by: 1 | -1, landing: Landing) => {
    const order = fileGroups(filterFiles(files, search, repo), summary).flatMap((g) => g.files)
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
    ],
    [],
  )
  useKeys(commands)

  const viewed = (f: ReviewFile, on: boolean) =>
    client
      .viewed(ownerOf(f, summary.key), { repo: f.repo, path: f.path, viewed: on })
      .catch((err) => toast({ title: 'The mark is not saved', body: errorText(err), state: 'fail' }))

  const writes = canWrite.value && summary.state !== 'merged'
  return (
    <div class="rv">
      <Head detail={detail} target={target} others={others} refusal={links?.refusal} />
      <PullRequests detail={detail} />
      {links && links.changes.length > 0 && (
        <div class="f rv-wrap">
          {links.changes.map((c) => (
            <ArborLink
              key={c.url}
              url={c.url}
              label={links.changes.length > 1 ? `Open ${c.title} in Arbor` : 'Open in Arbor'}
            />
          ))}
        </div>
      )}
      {!file && <p class="empty">No changed files.</p>}
      {file && (
        <div class="rv-grid">
          <FileList
            files={files}
            comments={comments}
            summary={summary}
            current={id}
            search={search}
            repo={repo}
            onPick={show}
          />
          <DiffView
            key={id}
            reviewKey={ownerOf(file, summary.key)}
            file={file}
            machine={machine}
            link={fileLink(links?.files ?? [], file, summary.key)}
            full={full}
            merged={summary.state === 'merged'}
            land={land}
            onStep={(by) => stepFile(by, by)}
            onViewed={writes ? (on) => void viewed(file, on) : undefined}
          />
        </div>
      )}
    </div>
  )
}

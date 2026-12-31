// The pure logic of the review desk.

import { ApiError, errorText } from '../../api/client'
import type {
  CodeAnchor,
  DiffHunk,
  DiffLine,
  FileDiff,
  LandedRepo,
  MergeRequest,
  MergeResult,
  NotPushed,
  ReviewComment,
  ReviewDetail,
  ReviewFile,
  ReviewFileLink,
  ReviewRepo,
  ReviewRound,
  ReviewSession,
  ReviewState,
  ReviewSummary,
  ReviewsPage,
  SubmitReview,
  Verdict,
} from '../../api/wire/review'
import { hasWords } from '../../shell/keys'
import type { StatusKind } from '../../ui/StatusGlyph'

export const count = (n: number, one: string, many = `${one}s`): string => `${n} ${n === 1 ? one : many}`

// ---- List

export type ListGroup = { id: string; title: string; rows: ReviewSummary[] }

const since = (r: ReviewSummary): number => Date.parse(r.readyAt ?? r.updatedAt)

// The sections of the list, each with the oldest row first. An empty section does not show.
export function listGroups(page: ReviewsPage): ListGroup[] {
  const rows = [...page.reviews].sort((a, b) => since(a) - since(b))
  const of = (id: string, title: string, keep: (r: ReviewSummary) => boolean): ListGroup => ({
    id,
    title,
    rows: rows.filter(keep),
  })
  return [
    of('plans', 'Plans to approve', (r) => r.kind === 'plan' && r.state === 'ready'),
    of('code', 'Code to review', (r) => r.kind === 'code' && r.state === 'ready'),
    of('waiting', 'Waiting for the agent', (r) => r.state === 'waiting'),
    of('conflict', 'Conflict', (r) => r.state === 'conflict'),
  ].filter((g) => g.rows.length > 0)
}

export type Mark = { state: StatusKind; word: string }

export function rowMark(r: ReviewSummary): Mark {
  if (r.state === 'conflict') return { state: 'fail', word: 'Conflict' }
  if (r.state === 'waiting') return { state: 'run', word: 'Agent works' }
  if (r.kind === 'plan') return { state: 'plan', word: 'Plan' }
  if (r.pending > 0) return { state: 'you', word: `${count(r.pending, 'note')} not sent` }
  if (r.approval?.stale) return { state: 'warn', word: 'Changed after approval' }
  if (r.approval) return { state: 'pass', word: 'Approved' }
  return { state: 'you', word: 'Your turn' }
}

type Counts = { files: number; added: number; removed: number }

export function totals(repos: Partial<Counts>[]): Counts {
  const sum = { files: 0, added: 0, removed: 0 }
  for (const r of repos) {
    sum.files += r.files ?? 0
    sum.added += r.added ?? 0
    sum.removed += r.removed ?? 0
  }
  return sum
}

export const repoNames = (repos: { name: string }[]): string =>
  [...new Set(repos.map((r) => r.name))].join(', ')

export function ago(iso: string, now: number): string {
  const min = Math.floor((now - Date.parse(iso)) / 60_000)
  if (min < 1) return 'now'
  if (min < 60) return `${min} min`
  if (min < 48 * 60) return `${Math.floor(min / 60)} h`
  return `${Math.floor(min / (24 * 60))} d`
}

// The path of the desk of a review, with no "/ui/".
export function deskPath(r: { kind: string; key: string; machine: string }): string {
  const key = encodeURIComponent(r.key)
  const path = r.kind === 'plan' ? `work/review/${key}` : `item/${key}/changes`
  return `${path}?machine=${encodeURIComponent(r.machine)}`
}

const quote = (s: string): string => (/^[\w./-]+$/.test(s) ? s : `'${s.replaceAll("'", `'\\''`)}'`)

// The primary checkout of a repo is the folder of its name in the root.
export const pushCommand = (n: NotPushed): string => `git -C ${quote(`${n.root}/${n.repo}`)} push`

// ---- The review of a key

export type Target = {
  machine: string | undefined
  fold: boolean // read the sub-items with their parent
  row: ReviewSummary | undefined
  others: string[] // other machines with a review of the same key
}

const sameKey = (a: string, b: string): boolean => a.toUpperCase() === b.toUpperCase()

// Finds where the code review of a key is, from the list of all machines with the merged rows.
export function findReview(page: ReviewsPage, key: string, machine: string | undefined): Target {
  const rows = page.reviews.filter((r) => r.kind === 'code' && sameKey(r.key, key))
  const here = rows.filter((r) => !machine || r.machine === machine)
  const row = here.find((r) => r.state !== 'merged') ?? here[0]
  const others = [...new Set(rows.map((r) => r.machine))].filter((m) => m !== (row?.machine ?? machine))
  if (row) {
    return { machine: row.machine, fold: row.state === 'merged' || !!row.parts, row, others }
  }
  // A sub-item has its own review in the row of its parent.
  const parent = page.reviews.find(
    (r) => (!machine || r.machine === machine) && r.parts?.some((p) => sameKey(p.key, key)),
  )
  if (parent) return { machine: parent.machine, fold: false, row: undefined, others }
  return { machine, fold: true, row: undefined, others }
}

// ---- The head of the code desk

export const viewedCount = (files: ReviewFile[]): number => files.filter((f) => readOf(f) === 'read').length

function baseText(repos: ReviewRepo[]): string {
  const several = new Set(repos.map((r) => r.name)).size > 1
  const where = (r: ReviewRepo) => (several ? ` in ${r.name}` : '')
  const conflicts = repos.filter((r) => r.merge === 'conflict')
  const moved = repos.filter((r) => r.merge !== 'conflict' && r.behind > 0)
  const said = new Set(conflicts.map((r) => `Conflict with ${r.base}${where(r)}.`))
  // A folded review has the same repo in each part.
  if (new Set(moved.map((r) => r.name)).size > 1) said.add(`The base has new commits in ${repoNames(moved)}.`)
  else if (moved[0])
    said.add(`${moved[0].base} has ${count(moved[0].behind, 'new commit')}${where(moved[0])}.`)
  const base = said.size ? [...said].join(' ') : `${repos[0]?.base ?? 'The base'} did not move.`
  return repos.some((r) => r.dirty) ? `${base} Some changes are not committed.` : base
}

// The one line that answers what there is to review.
export function deskAnswer(d: ReviewDetail): string {
  // A merged group has no commits ahead. Its files come from the landed ranges.
  const { landed, parts, repos, state } = d.summary
  const from = landed?.length && (!parts || state === 'merged') ? landed : repos
  const t = totals(from)
  const files = d.files.length
  const head = `${count(files, 'file')} in ${repoNames(from)}, +${t.added} −${t.removed}.`
  if (state === 'merged') return `${head} Merged.`
  return `${head} ${viewedCount(d.files)} of ${files} are read. ${baseText(repos)}`
}

export const pendingComments = (comments: ReviewComment[]): ReviewComment[] =>
  comments.filter((c) => c.state === 'pending')

// The one main button of the desk.
export function mainAction(d: ReviewDetail, canWrite: boolean): 'notes' | 'merge' | 'fix' | undefined {
  if (!canWrite || d.summary.state === 'merged') return undefined
  if (pendingComments(d.comments).length > 0) return 'notes'
  if (d.summary.state === 'conflict') return 'fix'
  return d.summary.mode === 'pr' ? undefined : 'merge'
}

// ---- Files

// The key of the review that holds a file: its own sub-item, else the review of the page.
export const ownerOf = (file: { item?: string }, key: string): string => file.item ?? key

export const fileID = (f: ReviewFile, key: string): string => `${ownerOf(f, key)}:${f.repo}/${f.path}`

// The types of a change and the read states that the panel can hide.
export const FILE_TYPES = ['A', 'M', 'D'] as const
export type Shown = (typeof FILE_TYPES)[number] | 'unread' | 'read'

// A renamed file counts as changed.
export const typeOf = (f: ReviewFile): Shown => (f.status === 'R' ? 'M' : f.status)
export const readOf = (f: ReviewFile): Shown => (f.viewed && !f.viewedStale ? 'read' : 'unread')

export type Filter = { search: string; repo: string; hide: ReadonlySet<string> }

export function filterFiles(files: ReviewFile[], { search, repo, hide }: Filter): ReviewFile[] {
  return files.filter(
    (f) =>
      (!repo || f.repo === repo) &&
      !hide.has(typeOf(f)) &&
      !hide.has(readOf(f)) &&
      hasWords(search, `${f.repo}/${f.path}`),
  )
}

// ---- Notes and lines

export const codeAnchor = (c: ReviewComment): CodeAnchor | undefined =>
  'path' in c.anchor ? c.anchor : undefined

export function fileComments(comments: ReviewComment[], f: ReviewFile, key: string): ReviewComment[] {
  return comments.filter((c) => {
    const a = codeAnchor(c)
    return a && c.key === ownerOf(f, key) && a.repo === f.repo && a.path === f.path
  })
}

export type Side = 'old' | 'new'
export type Pick = { side: Side; start: number; end: number } // start stays, end moves with Shift

export const numberOn = (line: DiffLine, side: Side): number | undefined =>
  side === 'old' ? line.old : line.new

export const lineSide = (line: DiffLine): Side => (line.kind === 'del' ? 'old' : 'new')

export function pickLine(pick: Pick | undefined, line: DiffLine, shift: boolean): Pick {
  const to = shift && pick ? numberOn(line, pick.side) : undefined
  if (pick && to !== undefined) return { ...pick, end: to }
  const side = lineSide(line)
  const at = numberOn(line, side) ?? 0
  return { side, start: at, end: at }
}

// The lines of a new note: the line with the focus, else the selection, else the first change.
export function notePick(d: FileDiff, pick: Pick | undefined, focused: number | undefined): Pick | undefined {
  const lines = flatLines(d)
  const line = focused === undefined ? undefined : lines[focused]
  if (line) return pick && inPick(pick, line) ? pick : pickLine(undefined, line, false)
  if (pick) return pick
  const first = lines[changeStarts(d.hunks)[0] ?? 0]
  return first && pickLine(undefined, first, false)
}

export function inPick(pick: Pick | undefined, line: DiffLine): boolean {
  if (!pick) return false
  const n = numberOn(line, pick.side)
  return n !== undefined && n >= Math.min(pick.start, pick.end) && n <= Math.max(pick.start, pick.end)
}

export function anchorOf(repo: string, path: string, pick: Pick): CodeAnchor {
  const from = Math.min(pick.start, pick.end)
  const line = Math.max(pick.start, pick.end)
  return { repo, path, line, side: pick.side, ...(from === line ? {} : { from }) }
}

export function linesLabel(a: { line: number; from?: number; side?: Side }): string {
  const lines = a.from && a.from !== a.line ? `lines ${a.from} to ${a.line}` : `line ${a.line}`
  return a.side === 'old' ? `${lines} (old)` : lines
}

export function placeLabel(c: ReviewComment): string {
  const a = c.anchor
  return 'path' in a ? `${a.repo}/${a.path}, ${linesLabel(a)}` : `Block ${a.block}`
}

// A note shows under the last line of its range.
export function commentsAt(comments: ReviewComment[], line: DiffLine): ReviewComment[] {
  return comments.filter((c) => {
    const a = codeAnchor(c)
    return a && numberOn(line, a.side ?? 'new') === a.line
  })
}

export const flatLines = (d: FileDiff): DiffLine[] => d.hunks.flatMap((h) => h.lines)

// The notes with a line that the diff does not show.
export function hiddenComments(comments: ReviewComment[], lines: DiffLine[]): ReviewComment[] {
  const shown = new Set(lines.flatMap((l) => commentsAt(comments, l)))
  return comments.filter((c) => !shown.has(c))
}

// The index of the first line of each block of changes, in the lines of all hunks.
export function changeStarts(hunks: DiffHunk[]): number[] {
  const starts: number[] = []
  let at = 0
  for (const h of hunks) {
    for (const [i, line] of h.lines.entries()) {
      if (line.kind !== 'ctx' && (i === 0 || h.lines[i - 1]?.kind === 'ctx')) starts.push(at + i)
    }
    at += h.lines.length
  }
  return starts
}

export function stepChange(starts: number[], at: number | undefined, by: 1 | -1): number | undefined {
  if (by > 0) return starts.find((s) => at === undefined || s > at)
  return [...starts].reverse().find((s) => at === undefined || s < at)
}

// ---- Rounds and submit

export function roundMark(r: ReviewRound): Mark {
  if (r.error) return { state: 'fail', word: 'Not sent' }
  if (r.answeredAt) return { state: 'pass', word: 'Answered' }
  if (r.delivery === 'none') {
    return r.verdict === 'approve'
      ? { state: 'pass', word: 'Approved' }
      : { state: 'idle', word: 'No prompt' }
  }
  if (r.delivery === 'queued' && !r.deliveredAt) {
    return { state: 'queue', word: 'Waits for the end of the turn' }
  }
  return { state: 'run', word: 'Agent works' }
}

// The reviews that one submit posts to. A folded review has one for each part that the submit can change.
export function submitKeys(d: ReviewDetail, verdict: Verdict): string[] {
  const { key, parts } = d.summary
  if (!parts) return [key]
  const noted = new Set(pendingComments(d.comments).map((c) => c.key))
  const ready = verdict === 'approve' || noted.size === 0
  const keys = parts.filter((p) => noted.has(p.key) || (ready && p.state === 'ready')).map((p) => p.key)
  return keys.length ? keys : [key]
}

export type SubmitTarget = { key: string; session: ReviewSession | undefined }

export function submitTargets(d: ReviewDetail, keys: string[]): SubmitTarget[] {
  return keys.map((key) => ({
    key,
    session: d.summary.parts ? d.summary.parts.find((p) => p.key === key)?.session : d.summary.session,
  }))
}

export function sessionText(s: ReviewSession | undefined): string {
  const name = s?.harness ? `The ${s.harness} session` : 'The session'
  if (s?.state === 'idle') return `${name} is idle. It gets the prompt now.`
  if (s?.state === 'working') {
    return `${name} works now. The prompt waits for the end of its turn, then the daemon sends it.`
  }
  if (s?.state === 'ended') {
    return 'The session has ended. The daemon starts a new session in the same place with the prompt.'
  }
  return 'No agent is known for a new session. Choose the agent.'
}

// The reason why an approval of code is not possible now.
export function approveBlocked(d: ReviewDetail): string | undefined {
  const { kind, parts, state } = d.summary
  if (kind === 'plan') return undefined
  if (parts) return parts.some((p) => p.state === 'ready') ? undefined : 'No part is ready to approve.'
  if (state === 'waiting') return 'The agent works. Approve after it ends.'
  if (state === 'conflict') return 'A repo has a conflict. Approve after the fix.'
  return undefined
}

export function submitLabel(kind: string, mode: string | undefined, v: Verdict, t: SubmitTarget[]): string {
  if (v === 'requestChanges') {
    return t.some((x) => x.session?.state === 'working') ? 'Submit, send at end of turn' : 'Submit'
  }
  if (kind === 'plan') return 'Approve plan'
  return mode === 'pr' ? 'Approve' : 'Approve, then merge…'
}

export type SubmitForm = {
  kind: 'code' | 'plan'
  verdict: Verdict
  summary: string
  tracker: boolean
  agent: string
}

// A round that was recorded and not sent has no new comment. The daemon takes it again only with a summary.
export function submitBody(f: SubmitForm, recorded: boolean): SubmitReview {
  const summary = f.summary.trim() || (recorded ? 'Send the last round again.' : '')
  return {
    kind: f.kind,
    verdict: f.verdict,
    postToTracker: f.tracker,
    writeTracker: true,
    ...(summary ? { summary } : {}),
    ...(f.agent ? { launch: { cli: f.agent, profile: '' } } : {}),
  }
}

export type Failed = { key: string; reason: string; recorded: boolean }
export type Sent = { sent: string[]; failed: Failed[]; tracker: string[] }

// Posts to one review after the other. A failure of one does not stop the next one.
export async function submitEach(keys: string[], post: (key: string) => Promise<ReviewRound>): Promise<Sent> {
  const done: Sent = { sent: [], failed: [], tracker: [] }
  for (const key of keys) {
    try {
      const round = await post(key)
      if (round.error) done.failed.push({ key, reason: round.error, recorded: true })
      else done.sent.push(key)
      if (round.trackerError) done.tracker.push(`${key}: ${round.trackerError}`)
    } catch (err) {
      done.failed.push({ key, reason: errorText(err), recorded: false })
    }
  }
  return done
}

export function sentText({ sent, failed }: Sent): string {
  const to = sent.length ? [`Sent to ${sent.join(', ')}.`] : []
  return [...to, ...failed.map((f) => `Not sent to ${f.key} (${f.reason.replace(/\.$/, '')}).`)].join(' ')
}

// ---- Merge

export type MergeRow = { key: string; lines: string[]; reason: string | undefined; merged: boolean }

function repoLine(r: ReviewRepo): string {
  if (r.merge === 'conflict') return `${r.name}: conflict in ${r.conflictFiles?.join(', ') ?? 'some files'}`
  if (r.ahead === 0) return `${r.name}: no commits to merge`
  if (r.merge === 'rebase') return `${r.name}: rebase, ${count(r.behind, 'new commit')} on ${r.base}`
  return `${r.name}: fast-forward`
}

function mergeRow(key: string, state: ReviewState, round: number, repos: ReviewRepo[]): MergeRow {
  let reason: string | undefined
  if (repos.some((r) => r.merge === 'conflict')) reason = 'a repo has a conflict'
  else if (state === 'waiting') reason = `the agent works${round ? ` on round ${round}` : ''}`
  else if (!repos.some((r) => r.ahead > 0)) reason = 'no commits to merge'
  const merged = state === 'merged'
  return { key, lines: repos.map(repoLine), reason: merged ? 'merged' : reason, merged }
}

// One row for each part of a folded review, else one row.
export function mergeRows({ summary: s }: ReviewDetail): MergeRow[] {
  if (!s.parts) return [mergeRow(s.key, s.state, s.round, s.repos)]
  return s.parts.map((p) =>
    mergeRow(
      p.key,
      p.state,
      p.round,
      s.repos.filter((r) => (r.item ?? s.key) === p.key),
    ),
  )
}

// The item goes to Done only when the merge takes all open parts.
export const canSetDone = (rows: MergeRow[], picked: string[]): boolean =>
  rows.every((r) => r.merged || picked.includes(r.key))

export function mergeRequest(
  rows: MergeRow[],
  picked: string[],
  removeGroup: boolean,
  setDone: boolean,
): MergeRequest {
  const all = canSetDone(rows, picked)
  return { removeGroup, setDone: setDone && all, ...(all ? {} : { items: picked }) }
}

const RESULTS = {
  merged: 'merged',
  rebased: 'rebased, then merged',
  conflict: 'conflict',
  skipped: 'skipped',
}

export function resultLines(res: MergeResult): string[] {
  return res.repos.map((r) => {
    const files = r.conflictFiles?.length ? ` in ${r.conflictFiles.join(', ')}` : ''
    return `${r.item ? `${r.item} ` : ''}${r.name}: ${RESULTS[r.result]}${files}`
  })
}

// The review that has a conflict after a merge.
export function conflictKey(res: MergeResult, key: string): string | undefined {
  const stopped = res.repos.find((r) => r.result === 'conflict')
  return stopped && (stopped.item ?? key)
}

// The daemon can still merge when the answer is lost. The page reads again and does not send again.
export const lostAnswer = (err: unknown): boolean =>
  err instanceof ApiError && [0, 502, 503, 504].includes(err.status)

// ---- Merged changes

export const hasRange = (l: LandedRepo): l is LandedRepo & { from: string } => l.source !== 'none' && !!l.from

// "mba:/Users/ada/app @ 829100e..dadb83a". With no range, only the place.
export function landedLink(l: LandedRepo, machine: string): string {
  const place = `${machine}:${l.path}`
  if (!hasRange(l)) return place
  const estimate = l.source === 'count' ? ' · estimate' : ''
  return `${place} @ ${l.from.slice(0, 7)}..${l.to.slice(0, 7)}${estimate}`
}

export const diffCommand = (l: LandedRepo & { from: string }): string =>
  `git -C ${quote(l.path)} diff ${l.from}..${l.to}`

// The compare page of GitHub, when the commits are on origin.
export const compareURL = (l: LandedRepo): string | undefined =>
  l.pushed && l.web && hasRange(l) ? `${l.web}/compare/${l.from}...${l.to}` : undefined

// ---- Arbor links

export function fileLink(links: ReviewFileLink[], f: ReviewFile, key: string): string | undefined {
  const owner = ownerOf(f, key)
  return links.find((l) => l.repo === f.repo && l.path === f.path && (l.item ?? key) === owner)?.url
}

// Arbor goes to a line with "#L<n>" (new side) or "#O<n>" (old side).
export const atLine = (url: string, side: Side, line: number): string =>
  `${url}#${side === 'old' ? 'O' : 'L'}${line}`

export const isLoopback = (url: string): boolean =>
  /^https?:\/\/(localhost|127\.0\.0\.1|\[::1\])[:/]/.test(`${url}/`)

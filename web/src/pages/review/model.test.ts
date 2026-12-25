import { describe, expect, it } from 'vitest'
import type {
  DiffHunk,
  DiffLine,
  ReviewComment,
  ReviewDetail,
  ReviewRepo,
  ReviewSummary,
  ReviewsPage,
} from '../../api/wire/review'
import {
  anchorOf,
  changeStarts,
  commentsAt,
  deskAnswer,
  deskPath,
  fileComments,
  fileGroups,
  findReview,
  hiddenComments,
  linesLabel,
  listGroups,
  mainAction,
  pickLine,
  pushCommand,
  rowMark,
  stepChange,
} from './model'

const repo = (patch: Partial<ReviewRepo> = {}): ReviewRepo => ({
  name: 'cli',
  base: 'main',
  branch: 'x-1',
  ahead: 1,
  behind: 0,
  dirty: false,
  files: 2,
  added: 10,
  removed: 4,
  merge: 'fastForward',
  ...patch,
})

const summary = (patch: Partial<ReviewSummary> = {}): ReviewSummary => ({
  key: 'X-1',
  kind: 'code',
  machine: 'mbp',
  root: '/w',
  state: 'ready',
  repos: [repo()],
  subitems: [],
  pending: 0,
  unanswered: 0,
  round: 0,
  updatedAt: '2026-01-02T00:00:00Z',
  ...patch,
})

const page = (...reviews: ReviewSummary[]): ReviewsPage => ({ reviews, notPushed: [] })

const comment = (patch: Partial<ReviewComment> = {}): ReviewComment => ({
  id: 'c1',
  key: 'X-1',
  anchor: { repo: 'cli', path: 'a.go', line: 3 },
  text: 'why',
  state: 'pending',
  round: 0,
  createdAt: '2026-01-02T00:00:00Z',
  ...patch,
})

const detail = (patch: Partial<ReviewDetail> = {}): ReviewDetail => ({
  summary: summary(),
  files: [{ repo: 'cli', path: 'a.go', status: 'M', added: 10, removed: 4, binary: false, viewed: true }],
  comments: [],
  rounds: [],
  ...patch,
})

describe('list', () => {
  it('puts each review in one section, the oldest first', () => {
    const groups = listGroups(
      page(
        summary({ key: 'new', readyAt: '2026-01-03T00:00:00Z' }),
        summary({ key: 'old', readyAt: '2026-01-01T00:00:00+01:00' }),
        summary({ key: 'plan', kind: 'plan' }),
        summary({ key: 'work', state: 'waiting' }),
        summary({ key: 'clash', state: 'conflict' }),
        summary({ key: 'done', state: 'merged' }),
      ),
    )
    expect(groups.map((g) => [g.title, g.rows.map((r) => r.key)])).toEqual([
      ['Plans to approve', ['plan']],
      ['Code to review', ['old', 'new']],
      ['Waiting for the agent', ['work']],
      ['Conflict', ['clash']],
    ])
  })

  it.each<[Partial<ReviewSummary>, string]>([
    [{}, 'Your turn'],
    [{ kind: 'plan' }, 'Plan'],
    [{ state: 'waiting' }, 'Agent works'],
    [{ state: 'conflict', pending: 2 }, 'Conflict'],
    [{ pending: 1 }, '1 note not sent'],
    [{ approval: { at: '', heads: [], round: 1, stale: false } }, 'Approved'],
    [{ approval: { at: '', heads: [], round: 1, stale: true } }, 'Changed after approval'],
  ])('gives the word of the row %o', (patch, word) => {
    expect(rowMark(summary(patch)).word).toBe(word)
  })

  it('links each review to its desk', () => {
    expect(deskPath(summary())).toBe('item/X-1/changes?machine=mbp')
    expect(deskPath(summary({ kind: 'plan', machine: 'my mini' }))).toBe('work/review/X-1?machine=my%20mini')
  })

  it.each([
    ['/w', 'git -C /w/cli push'],
    ["/it's mine", "git -C '/it'\\''s mine/cli' push"],
  ])('quotes the folder %s of the push command', (root, command) => {
    expect(pushCommand({ root, repo: 'cli', base: 'main', ahead: 1 })).toBe(command)
  })
})

describe('the review of a key', () => {
  const parent = summary({
    key: 'X-9',
    machine: 'mini',
    parts: [{ key: 'X-10', root: '/w', state: 'ready', pending: 0, unanswered: 0, round: 0 }],
  })
  const all = page(summary(), summary({ machine: 'mini', state: 'merged' }), parent)

  it.each<[string, string | undefined, string | undefined, boolean, string[]]>([
    ['x-1', undefined, 'mbp', false, ['mini']],
    ['X-1', 'mini', 'mini', true, ['mbp']],
    ['X-9', undefined, 'mini', true, []],
    ['X-10', undefined, 'mini', false, []],
    ['X-77', 'mbp', 'mbp', true, []],
  ])('finds %s on %s', (key, asked, machine, fold, others) => {
    expect(findReview(all, key, asked)).toMatchObject({ machine, fold, others })
  })
})

describe('the head of the desk', () => {
  it.each<[Partial<ReviewRepo>[], string]>([
    [[{}], '1 file in cli, +10 −4. 1 of 1 are read. main did not move.'],
    [[{ behind: 2 }], '1 file in cli, +10 −4. 1 of 1 are read. main has 2 new commits.'],
    [
      [{ merge: 'conflict' }, { name: 'web', dirty: true }],
      '1 file in cli, web, +20 −8. 1 of 1 are read. Conflict with main in cli. Some changes are not committed.',
    ],
  ])('answers for the repos %o', (repos, answer) => {
    expect(deskAnswer(detail({ summary: summary({ repos: repos.map(repo) }) }))).toBe(answer)
  })

  it.each<[Partial<ReviewDetail>, boolean, string | undefined]>([
    [{}, true, 'merge'],
    [{}, false, undefined],
    [{ comments: [comment()] }, true, 'notes'],
    [{ summary: summary({ state: 'conflict' }) }, true, 'fix'],
    [{ summary: summary({ state: 'merged' }) }, true, undefined],
    [{ summary: summary({ mode: 'pr' }) }, true, undefined],
  ])('has one main action %#', (patch, canWrite, action) => {
    expect(mainAction(detail(patch), canWrite)).toBe(action)
  })
})

const lines: DiffLine[] = [
  { kind: 'ctx', old: 1, new: 1, text: 'a' },
  { kind: 'del', old: 2, text: 'b' },
  { kind: 'add', new: 2, text: 'B' },
  { kind: 'ctx', old: 3, new: 3, text: 'c' },
  { kind: 'add', new: 4, text: 'd' },
]

describe('line selection', () => {
  const pick = (...clicks: [line: number, shift: boolean][]) => {
    let p: ReturnType<typeof pickLine> | undefined
    for (const [i, shift] of clicks) p = pickLine(p, lines[i] as DiffLine, shift)
    return anchorOf('cli', 'a.go', p as NonNullable<typeof p>)
  }

  it.each<[string, [number, boolean][], object, string]>([
    ['one added line', [[2, false]], { line: 2, side: 'new' }, 'line 2'],
    ['one removed line', [[1, false]], { line: 2, side: 'old' }, 'line 2 (old)'],
    [
      'a range down',
      [
        [2, false],
        [4, true],
      ],
      { from: 2, line: 4, side: 'new' },
      'lines 2 to 4',
    ],
    [
      'a range up',
      [
        [4, false],
        [0, true],
      ],
      { from: 1, line: 4, side: 'new' },
      'lines 1 to 4',
    ],
    [
      'a range of the old side',
      [
        [1, false],
        [3, true],
      ],
      { from: 2, line: 3, side: 'old' },
      'lines 2 to 3 (old)',
    ],
    [
      'a line with no number on the side starts again',
      [
        [1, false],
        [4, true],
      ],
      { line: 4, side: 'new' },
      'line 4',
    ],
  ])('makes the anchor of %s', (_name, clicks, anchor, label) => {
    const got = pick(...clicks)
    expect(got).toEqual({ repo: 'cli', path: 'a.go', ...anchor })
    expect(linesLabel(got)).toBe(label)
  })

  it('shows each note under its last line, and the rest above the diff', () => {
    const old = comment({ anchor: { repo: 'cli', path: 'a.go', line: 2, side: 'old' } })
    const gone = comment({ id: 'c2', anchor: { repo: 'cli', path: 'a.go', line: 90 } })
    expect(commentsAt([old, gone], lines[1] as DiffLine)).toEqual([old])
    expect(commentsAt([old, gone], lines[2] as DiffLine)).toEqual([])
    expect(hiddenComments([old, gone], lines)).toEqual([gone])
  })

  it('steps through the blocks of changes', () => {
    const hunk = (list: DiffLine[]) => ({ lines: list }) as DiffHunk
    const starts = changeStarts([hunk(lines), hunk(lines.slice(1, 3))])
    expect(starts).toEqual([1, 4, 5])
    expect([stepChange(starts, undefined, 1), stepChange(starts, 1, 1), stepChange(starts, 5, 1)]).toEqual([
      1,
      4,
      undefined,
    ])
    expect([stepChange(starts, undefined, -1), stepChange(starts, 4, -1)]).toEqual([5, 1])
  })
})

describe('a folded review', () => {
  const folded = summary({
    key: 'X-9',
    parts: [],
    repos: [repo({ item: 'X-10', dirty: true }), repo({ item: 'X-9' })],
  })
  const files = [
    {
      repo: 'cli',
      path: 'a.go',
      item: 'X-10',
      status: 'M',
      added: 1,
      removed: 0,
      binary: false,
      viewed: false,
    },
    {
      repo: 'cli',
      path: 'a.go',
      item: 'X-9',
      status: 'M',
      added: 1,
      removed: 0,
      binary: false,
      viewed: false,
    },
  ] as const

  it('groups the files by sub-item and keeps the notes of each one', () => {
    expect(fileGroups([...files], folded).map((g) => [g.id, g.uncommitted, g.files.length])).toEqual([
      ['X-10', true, 1],
      ['X-9', false, 1],
    ])
    const notes = [comment({ key: 'X-10' }), comment({ id: 'c2', key: 'X-9' })]
    expect(fileComments(notes, files[0], 'X-9').map((c) => c.id)).toEqual(['c1'])
  })
})

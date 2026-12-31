import { describe, expect, it } from 'vitest'
import { ApiError } from '../../api/client'
import type {
  DiffHunk,
  DiffLine,
  LandedRepo,
  ReviewComment,
  ReviewDetail,
  ReviewFile,
  ReviewRepo,
  ReviewRound,
  ReviewSummary,
  ReviewsPage,
} from '../../api/wire/review'
import {
  anchorOf,
  changeStarts,
  commentsAt,
  compareURL,
  conflictKey,
  deskAnswer,
  deskPath,
  diffCommand,
  type Filter,
  fileComments,
  filterFiles,
  findReview,
  hasRange,
  hiddenComments,
  landedLink,
  linesLabel,
  listGroups,
  lostAnswer,
  mainAction,
  mergeRequest,
  mergeRows,
  pickLine,
  pushCommand,
  resultLines,
  roundMark,
  rowMark,
  sentText,
  stepChange,
  submitBody,
  submitEach,
  submitKeys,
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

const landed: LandedRepo = {
  name: 'cli',
  path: '/w/cli',
  base: 'main',
  from: 'aaaaaaaaaa',
  to: 'bbbbbbbbbb',
  web: 'https://github.com/o/cli',
  source: 'merge',
  commits: 2,
  pushed: true,
}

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
    [
      [{ behind: 2 }, { name: 'web', behind: 1 }, { behind: 3 }],
      '1 file in cli, web, +30 −12. 1 of 1 are read. The base has new commits in cli, web.',
    ],
  ])('answers for the repos %o', (repos, answer) => {
    expect(deskAnswer(detail({ summary: summary({ repos: repos.map(repo) }) }))).toBe(answer)
  })

  it('counts the landed range of a merged review', () => {
    const merged = summary({
      state: 'merged',
      repos: [repo({ added: 0 }), repo({ name: 'web' })],
      landed: [{ ...landed, files: 1, added: 5, removed: 1 }],
    })
    expect(deskAnswer(detail({ summary: merged }))).toBe('1 file in cli, +5 −1. Merged.')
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

describe('the filter of the files', () => {
  const files = [
    { repo: 'cli', path: 'new.go', status: 'A', viewed: true },
    { repo: 'cli', path: 'moved.go', status: 'R', viewed: true, viewedStale: true },
    { repo: 'web', path: 'gone.ts', status: 'D', viewed: false },
  ] as ReviewFile[]

  it.each<[string, Partial<Filter>, string[]]>([
    ['nothing', {}, ['new.go', 'moved.go', 'gone.ts']],
    ['a repo', { repo: 'web' }, ['gone.ts']],
    ['the words', { search: 'cli mov' }, ['moved.go']],
    ['the changed files, with the renamed ones', { hide: new Set(['M']) }, ['new.go', 'gone.ts']],
    ['the read files, not those that changed later', { hide: new Set(['read']) }, ['moved.go', 'gone.ts']],
    ['two types', { hide: new Set(['A', 'D']) }, ['moved.go']],
  ])('uses %s', (_, filter, want) => {
    const all = { search: '', repo: '', hide: new Set<string>(), ...filter }
    expect(filterFiles(files, all).map((f) => f.path)).toEqual(want)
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

  it('keeps the notes of each sub-item', () => {
    const notes = [comment({ key: 'X-10' }), comment({ id: 'c2', key: 'X-9' })]
    expect(fileComments(notes, files[0], 'X-9').map((c) => c.id)).toEqual(['c1'])
  })
})

const round = (patch: Partial<ReviewRound> = {}): ReviewRound => ({
  n: 1,
  verdict: 'requestChanges',
  count: 1,
  delivery: 'sent',
  submittedAt: '2026-01-02T00:00:00Z',
  ...patch,
})

const part = (key: string, state: ReviewSummary['state'] = 'ready') => ({
  key,
  state,
  root: '/w',
  pending: 0,
  unanswered: 0,
  round: 2,
})

const parts = detail({
  summary: summary({
    key: 'X-9',
    parts: [part('X-10'), part('X-11', 'waiting'), part('X-12', 'merged'), part('X-9')],
    repos: [
      repo({ item: 'X-10', merge: 'rebase', behind: 3 }),
      repo({ item: 'X-11' }),
      repo({ item: 'X-9', ahead: 0 }),
    ],
  }),
  comments: [comment({ key: 'X-11' })],
})

describe('submit', () => {
  it.each<[ReviewDetail, 'approve' | 'requestChanges', string[]]>([
    [detail(), 'approve', ['X-1']],
    [parts, 'requestChanges', ['X-11']],
    [parts, 'approve', ['X-10', 'X-11', 'X-9']],
    [{ ...parts, comments: [] }, 'requestChanges', ['X-10', 'X-9']],
  ])('posts to each part that it can change %#', (d, verdict, keys) => {
    expect(submitKeys(d, verdict)).toEqual(keys)
  })

  it('tells which part failed, and continues', async () => {
    const sent = await submitEach(['X-10', 'X-11', 'X-9'], async (key) => {
      if (key === 'X-10') throw new ApiError(409, 'The review is merged.')
      return round(key === 'X-11' ? { error: 'no agent', delivery: 'newSession' } : { trackerError: 'down' })
    })
    expect(sentText(sent)).toBe(
      'Sent to X-9. Not sent to X-10 (The review is merged). Not sent to X-11 (no agent).',
    )
    expect(sent.failed.map((f) => f.recorded)).toEqual([false, true])
    expect(sent.tracker).toEqual(['X-9: down'])
  })

  const form = { kind: 'code', verdict: 'requestChanges', summary: ' ', tracker: false, agent: '' } as const

  it('sends a summary and an agent only when they exist', () => {
    const base = { kind: 'code', verdict: 'requestChanges', postToTracker: false, writeTracker: true }
    expect(submitBody(form, false)).toEqual(base)
    expect(submitBody({ ...form, agent: 'claude' }, true)).toEqual({
      ...base,
      summary: 'Send the last round again.',
      launch: { cli: 'claude', profile: '' },
    })
  })

  it.each<[Partial<ReviewRound>, string]>([
    [{}, 'Agent works'],
    [{ delivery: 'queued' }, 'Waits for the end of the turn'],
    [{ delivery: 'none' }, 'No prompt'],
    [{ delivery: 'none', verdict: 'approve' }, 'Approved'],
    [{ error: 'x' }, 'Not sent'],
    [{ answeredAt: '2026-01-03T00:00:00Z' }, 'Answered'],
  ])('gives the word of the round %o', (patch, word) => {
    expect(roundMark(round(patch)).word).toBe(word)
  })
})

describe('merge', () => {
  const rows = mergeRows(parts)

  it('has one row for each part with the reason that stops it', () => {
    expect(rows.map((r) => [r.key, r.lines, r.reason])).toEqual([
      ['X-10', ['cli: rebase, 3 new commits on main'], undefined],
      ['X-11', ['cli: fast-forward'], 'the agent works on round 2'],
      ['X-12', [], 'merged'],
      ['X-9', ['cli: no commits to merge'], 'no commits to merge'],
    ])
    expect(mergeRows(detail({ summary: summary({ repos: [repo({ merge: 'conflict' })] }) }))[0]?.reason).toBe(
      'a repo has a conflict',
    )
  })

  it.each<[string[], object]>([
    [['X-10', 'X-11', 'X-9'], { removeGroup: true, setDone: true }],
    [['X-10'], { removeGroup: true, setDone: false, items: ['X-10'] }],
  ])('sets the item to Done only with all open parts %s', (picked, request) => {
    expect(mergeRequest(rows, picked, true, true)).toEqual(request)
  })

  it('tells the result of each repo and finds the conflict', () => {
    const res = {
      merged: false,
      removed: false,
      notPushed: [],
      repos: [
        { name: 'cli', result: 'rebased' as const },
        { name: 'web', item: 'X-10', result: 'conflict' as const, conflictFiles: ['a.ts'] },
      ],
    }
    expect(resultLines(res)).toEqual(['cli: rebased, then merged', 'X-10 web: conflict in a.ts'])
    expect(conflictKey(res, 'X-9')).toBe('X-10')
    expect(conflictKey({ ...res, repos: [] }, 'X-9')).toBeUndefined()
  })

  it.each([
    [new ApiError(0, 'no connection'), true],
    [new ApiError(504, 'time'), true],
    [new ApiError(409, 'The session works.'), false],
  ])('reads again after a lost answer: %s', (err, lost) => {
    expect(lostAnswer(err)).toBe(lost)
  })
})

describe('a merged change', () => {
  it.each<[Partial<LandedRepo>, string, string | undefined]>([
    [{}, 'mbp:/w/cli @ aaaaaaa..bbbbbbb', 'https://github.com/o/cli/compare/aaaaaaaaaa...bbbbbbbbbb'],
    [{ source: 'count', pushed: false }, 'mbp:/w/cli @ aaaaaaa..bbbbbbb · estimate', undefined],
    [{ source: 'none' }, 'mbp:/w/cli', undefined],
  ])('gives the links of %o', (patch, link, compare) => {
    expect(landedLink({ ...landed, ...patch }, 'mbp')).toBe(link)
    expect(compareURL({ ...landed, ...patch })).toBe(compare)
  })

  it('gives the git diff command of a range', () => {
    expect(hasRange(landed) && diffCommand(landed)).toBe('git -C /w/cli diff aaaaaaaaaa..bbbbbbbbbb')
  })
})

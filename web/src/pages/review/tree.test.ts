import { describe, expect, it } from 'vitest'
import type { ReviewFile, ReviewSummary } from '../../api/wire/review'
import { fileRows, stepFiles, type TreeView } from './tree'

const file = (path: string, repo = 'cli', item?: string): ReviewFile => ({
  repo,
  path,
  status: 'M',
  added: 1,
  removed: 0,
  binary: false,
  viewed: false,
  ...(item ? { item } : {}),
})

const review = (patch: Partial<ReviewSummary> = {}): ReviewSummary => ({
  key: 'X-1',
  kind: 'code',
  machine: 'mbp',
  root: '/w',
  state: 'ready',
  repos: [],
  subitems: [],
  pending: 0,
  unanswered: 0,
  round: 0,
  updatedAt: '2026-01-02T00:00:00Z',
  ...patch,
})

const draw = (files: ReviewFile[], summary: ReviewSummary, view?: TreeView) =>
  fileRows(files, summary, view).map((r) => {
    const mark = r.kind === 'file' ? '' : `${r.open ? '-' : '+'} `
    const end = r.kind === 'file' ? '' : ` ${r.files.length}${r.uncommitted ? ' uncommitted' : ''}`
    return `${'  '.repeat(r.depth)}${mark}${r.name}${end}`
  })

const plain = [
  'web/src/b.ts',
  'main.go',
  'web/src/a10.ts',
  'web/src/a9_test.ts',
  'web/src/a9.ts',
  'web/src/ui/x/y.ts',
  'docs/a.md',
].map((p) => file(p))
const part = (key: string) => ({
  key,
  state: 'ready' as const,
  root: '/w',
  pending: 0,
  unanswered: 0,
  round: 0,
})
const folded = review({ parts: [part('X-2'), part('X-1')] })
const several = [file('a.go', 'cli', 'X-2'), file('b.go', 'cloud', 'X-2'), file('c.go', 'cli')]

describe('file rows', () => {
  it.each<[string, ReviewFile[], ReviewSummary, TreeView, string[]]>([
    [
      'draws folders first, and a chain of folders as one row',
      plain,
      review(),
      {},
      [
        '- cli 7',
        '  - docs 1',
        '    a.md',
        '  - web/src 5',
        '    - ui/x 1',
        '      y.ts',
        '    a9.ts',
        '    a9_test.ts',
        '    a10.ts',
        '    b.ts',
        '  main.go',
      ],
    ],
    [
      'hides what is in a closed folder',
      plain,
      review(),
      { closed: new Set(['/cli/web/src/', '/cli/docs/']) },
      ['- cli 7', '  + docs 1', '  + web/src 5', '  main.go'],
    ],
    [
      'has no folders in the list',
      plain.slice(0, 2),
      review(),
      { list: true },
      ['- cli 2', '  b.ts', '  main.go'],
    ],
    [
      'puts the repos below their ticket',
      several,
      folded,
      {},
      ['- X-2 2', '  - cli 1', '    a.go', '  - cloud 1', '    b.go', '- X-1 1', '  - cli 1', '    c.go'],
    ],
    [
      'puts the tickets below their repo',
      several,
      folded,
      { byRepo: true },
      ['- cli 2', '  - X-2 1', '    a.go', '  - X-1 1', '    c.go', '- cloud 1', '  - X-2 1', '    b.go'],
    ],
  ])('%s', (_, files, summary, view, want) => {
    expect(draw(files, summary, view)).toEqual(want)
  })

  it('marks the repo of the ticket with changes that are not committed', () => {
    const dirty = { base: 'main', branch: 'x', ahead: 1, behind: 0, files: 1, added: 1, removed: 0 }
    const repos = [{ ...dirty, name: 'cli', item: 'X-2', dirty: true, merge: 'fastForward' as const }]
    expect(draw(several, { ...folded, repos }).filter((r) => r.includes('uncommitted'))).toEqual([
      '  - cli 1 uncommitted',
    ])
  })

  it('steps through the files of closed rows too', () => {
    const steps = stepFiles(plain, review(), { closed: new Set(['/cli']) })
    expect(steps.map((f) => f.path)).toEqual([
      'docs/a.md',
      'web/src/ui/x/y.ts',
      'web/src/a9.ts',
      'web/src/a9_test.ts',
      'web/src/a10.ts',
      'web/src/b.ts',
      'main.go',
    ])
  })
})

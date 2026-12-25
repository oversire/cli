import { describe, expect, it } from 'vitest'
import type { CleanupLine, GroupWorktrees, WorktreeInfo } from '../../api/wire/daemon'
import { bulkRemoval, changes, guessText, removal, trees } from './worktreesModel'

const tree = (path: string, more: Partial<WorktreeInfo> = {}): WorktreeInfo => ({
  path,
  repo: `/w/${path.split('/').at(-1)}`,
  branch: 'b',
  base: 'main',
  uncommitted: 0,
  ahead: 0,
  ...more,
})

const line = (id: string, more: Partial<CleanupLine>): CleanupLine => ({
  id,
  kind: 'worktree',
  title: id,
  detail: `Why ${id}.`,
  safe: true,
  removable: true,
  machine: 'mini',
  ...more,
})

const binding = {
  updatedAt: '2026-01-01T00:00:00Z',
  source: 'link' as const,
  root: '/w',
  machine: 'mini',
  branch: 'b',
}

const list: GroupWorktrees = {
  machines: [
    {
      machine: 'mini',
      worktrees: [
        tree('/w/.wt/abc-1/cli'),
        tree('/w/.wt/abc-1/cloud'),
        tree('/w/a/dirty'),
        tree('/w/b/live', { session: 's1' }),
        tree('/w/.wt/abc-4/cli'),
        tree('/w/c/quick', { guess: { key: 'ABC-9', from: 'cwd' } }),
      ],
    },
  ],
  bindings: [
    { ...binding, key: 'ABC-5', group: '.wt/abc-4', mode: 'parent' },
    { ...binding, key: 'ABC-4', group: '.wt/abc-4', mode: 'own' },
  ],
}

const lines = {
  'ABC-1': [
    line('group', { kind: 'group', folder: '/w/.wt/abc-1' }),
    line('branch', { kind: 'localBranch', folder: '/w/cli' }),
    line('pr', { kind: 'pr', safe: false, removable: false }),
  ],
  'ABC-2': [line('dirty', { folder: '/w/a/dirty', safe: false })],
  'ABC-3': [
    line('live', { kind: 'session', folder: '/w/b/live', safe: false, removable: false }),
    // The same folder on another machine.
    line('other', { folder: '/w/c/quick', machine: 'mbp' }),
  ],
}

const rows = trees(list, lines)
const row = (name: string) => {
  const found = rows.find((t) => t.name === name)
  if (!found) throw new Error(name)
  return found
}

describe('the groups', () => {
  it.each([
    ['abc-1/cli', 'finished', 'ABC-1', '/w/.wt/abc-1'],
    ['abc-1/cloud', 'finished', 'ABC-1', '/w/.wt/abc-1'],
    ['dirty', 'unsafe', 'ABC-2', '/w/a/dirty'],
    ['live', 'unsafe', 'ABC-3', '/w/b/live'],
    ['abc-4/cli', 'progress', 'ABC-4', '/w/.wt/abc-4/cli'],
    ['quick', 'unlinked', '', '/w/c/quick'],
  ])('puts %s in %s', (name, state, key, dir) => {
    expect(row(name)).toMatchObject({ state, key, dir })
  })
})

describe('the removal of one row', () => {
  it('asks for a safe row, with the name of its group', () => {
    expect(removal(row('abc-1/cli'))).toEqual({
      title: 'Remove .wt/abc-1?',
      body: 'OverSire runs orca worktree rm. The tracker item does not change.',
      risk: false,
      args: { key: 'ABC-1', lines: ['group'], force: false },
    })
  })

  it('forces a row that is not safe, and tells why', () => {
    expect(removal(row('dirty'))).toEqual({
      title: 'Remove dirty?',
      body: 'Why dirty. OverSire forces the removal. Changes that are not in the base branch are lost.',
      risk: true,
      args: { key: 'ABC-2', lines: ['dirty'], force: true },
    })
  })

  it.each(['live', 'abc-4/cli', 'quick'])('does not remove %s', (name) => {
    expect(removal(row(name))).toBeUndefined()
  })
})

describe('the removal of the finished rows', () => {
  it('sends the safe lines of each item', () => {
    expect(bulkRemoval(rows, lines)).toEqual({
      label: 'Remove 2 worktrees…',
      title: 'Remove 2 worktrees?',
      body: 'OverSire runs orca worktree rm for each worktree. A local branch is deleted only when it is merged. A remote branch is deleted only when its PR is merged. The tracker items do not change.',
      calls: [{ key: 'ABC-1', lines: ['group', 'branch'] }],
    })
    expect(
      bulkRemoval(
        rows.filter((t) => t.state !== 'finished'),
        lines,
      ),
    ).toBeUndefined()
  })
})

describe('the text of a row', () => {
  it.each([
    [{}, ''],
    [{ uncommitted: 1, ahead: 2 }, '1 file not committed · 2 commits not on main'],
    [{ ahead: 1, base: '' }, '1 commit not on the base'],
  ])('tells the changes %j', (more, text) => expect(changes(tree('/w/a', more))).toBe(text))

  it.each<['cwd' | 'branch' | 'prompt', string]>([
    ['cwd', 'folder name'],
    ['branch', 'branch name'],
    ['prompt', 'session prompt'],
  ])('names the source %s of a guess', (from, word) => {
    expect(guessText(tree('/w/a', { guess: { key: 'ABC-9', from } }))).toBe(`Likely ABC-9, from the ${word}`)
  })
})

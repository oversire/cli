// The rows of Work › Worktrees. The daemon reads each rule again before a removal.
import type { CleanupLine, GroupWorktrees, WorktreeInfo } from '../../api/wire/daemon'
import type { WorktreeBinding } from '../../api/wire/store'

export type State = 'finished' | 'unsafe' | 'progress' | 'linked' | 'unlinked'

export const STATES: [State, string][] = [
  ['finished', 'Finished'],
  ['unsafe', 'Done, but not safe to remove'],
  ['progress', 'In progress'],
  ['linked', 'Linked to an item'],
  ['unlinked', 'Not linked to an item'],
]

export type Tree = WorktreeInfo & {
  machine: string
  name: string // the folder name, with the name of its group
  dir: string // the folder that a link binds
  key: string // "" with no item
  state: State
  lines: CleanupLine[] // the cleanup lines of the folder
}

export type Lines = Record<string, CleanupLine[]> // the lines of each finished item

const parent = (path: string) => path.slice(0, path.lastIndexOf('/'))
const base = (path: string) => path.slice(path.lastIndexOf('/') + 1)
export const repoName = (w: WorktreeInfo) => base(w.repo)

function folderName(path: string): string {
  return base(parent(parent(path))) === '.wt' ? `${base(parent(path))}/${base(path)}` : base(path)
}

// A line of a worktree group or of a card on the group folder is a line of each worktree in it.
function covers(l: CleanupLine, path: string): boolean {
  if (l.kind === 'worktree') return l.folder === path
  if (l.kind === 'group') return l.folder === parent(path)
  if (l.kind === 'card' || l.kind === 'session') return l.folder === path || l.folder === parent(path)
  return false
}

function dirOf(b: WorktreeBinding): string {
  return (b.group.startsWith('/') ? b.group : `${b.root}/${b.group}`).replace(/\/+$/, '')
}

// The item that owns the folder. A sub-item that shares the group of its parent does not own it.
function bound(bindings: WorktreeBinding[], machine: string, path: string): string {
  const of = bindings.filter(
    (b) => b.machine === machine && (path === dirOf(b) || path.startsWith(`${dirOf(b)}/`)),
  )
  return (of.find((b) => b.mode !== 'parent') ?? of[0])?.key ?? ''
}

// The cleanup lines of one folder, and the finished item that owns it.
function linesOf(lines: Lines, machine: string, path: string): { key: string; own: CleanupLine[] } {
  const hits = Object.entries(lines)
    .map(([key, all]) => ({ key, own: all.filter((l) => l.machine === machine && covers(l, path)) }))
    .filter((h) => h.own.length)
  return { key: hits[0]?.key ?? '', own: hits.flatMap((h) => h.own) }
}

// Without the lines, a tree with an item can be finished: it is only linked.
function stateOf(w: WorktreeInfo, own: CleanupLine[], key: string, known: boolean): State {
  if (!own.length) return key ? (known ? 'progress' : 'linked') : 'unlinked'
  return !w.session && own.every((l) => l.safe && l.removable) ? 'finished' : 'unsafe'
}

// The lines that the page shows. The first lines wait while stay is true, so that the groups do not move.
export function shownLines(
  shown: Lines | undefined,
  now: Lines | undefined,
  stay: boolean,
): Lines | undefined {
  return !shown && stay ? undefined : now
}

export function trees(list: GroupWorktrees, lines: Lines | undefined): Tree[] {
  const rows = list.machines.flatMap((m) =>
    m.worktrees.map((w) => {
      const { key: done, own } = linesOf(lines ?? {}, m.machine, w.path)
      const key = done || bound(list.bindings, m.machine, w.path)
      // A group of repos is linked as one folder.
      const group = m.worktrees.some((o) => o.repo !== w.repo && parent(o.path) === parent(w.path))
      const dir = group ? parent(w.path) : w.path
      const name = folderName(w.path)
      const state = stateOf(w, own, key, !!lines)
      return { ...w, machine: m.machine, name, dir, key, state, lines: own }
    }),
  )
  return rows.sort((a, b) => a.name.localeCompare(b.name) || a.machine.localeCompare(b.machine))
}

const count = (n: number, one: string) => `${n} ${one}${n === 1 ? '' : 's'}`

export function changes(w: WorktreeInfo): string {
  return [
    w.uncommitted > 0 && `${count(w.uncommitted, 'file')} not committed`,
    w.ahead > 0 && `${count(w.ahead, 'commit')} not on ${w.base || 'the base'}`,
  ]
    .filter(Boolean)
    .join(' · ')
}

export function guessText(w: WorktreeInfo): string {
  if (!w.guess) return ''
  const from = { cwd: 'folder name', branch: 'branch name', prompt: 'session prompt' }
  return `Likely ${w.guess.key}, from the ${from[w.guess.from]}`
}

export type Removal = {
  title: string
  body: string
  risk: boolean
  args: { key: string; lines: string[]; force: boolean }
}

// How to remove one row, or undefined when the daemon refuses it also with force: a live agent, a main
// checkout, or a worktree group that is not safe.
export function removal(t: Tree): Removal | undefined {
  if (!t.lines.length || t.session) return undefined
  if (!t.lines.every((l) => l.removable && (l.safe || l.kind !== 'group'))) return undefined
  const unsafe = t.lines.filter((l) => !l.safe)
  const group = t.lines.find((l) => l.kind === 'group')?.folder
  return {
    title: `Remove ${group ? `.wt/${base(group)}` : t.name}?`,
    body: unsafe.length
      ? `${unsafe.map((l) => l.detail).join(' ')} OverSire forces the removal. Changes that are not in the base branch are lost.`
      : 'OverSire runs orca worktree rm. The tracker item does not change.',
    risk: unsafe.length > 0,
    args: { key: t.key, lines: t.lines.map((l) => l.id), force: unsafe.length > 0 },
  }
}

export type BulkRemoval = {
  label: string
  title: string
  body: string
  calls: { key: string; lines: string[] }[]
}

// The removal of each finished worktree, with the safe branches and terminals of its item.
export function bulkRemoval(rows: Tree[], lines: Lines): BulkRemoval | undefined {
  const done = rows.filter((t) => t.state === 'finished')
  if (!done.length) return undefined
  const calls = [...new Set(done.map((t) => t.key))].sort().map((key) => ({
    key,
    lines: (lines[key] ?? []).filter((l) => l.safe && l.removable).map((l) => l.id),
  }))
  return {
    label: `Remove ${count(done.length, 'worktree')}…`,
    title: `Remove ${count(done.length, 'worktree')}?`,
    body:
      'OverSire runs orca worktree rm for each worktree. A local branch is deleted only when it is merged. ' +
      'A remote branch is deleted only when its PR is merged. The tracker items do not change.',
    calls,
  }
}

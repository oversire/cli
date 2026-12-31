// The rows of the file panel: tickets, repos and folders that fold, and their files.
import type { ReviewFile, ReviewSummary } from '../../api/wire/review'
import { fileID, ownerOf } from './model'

export type HeadRow = {
  kind: 'item' | 'repo' | 'folder'
  id: string
  name: string
  depth: number
  files: ReviewFile[] // all files below it
  open: boolean
  uncommitted: boolean
}
export type FileRow = { kind: 'file'; id: string; name: string; depth: number; file: ReviewFile }
export type Row = HeadRow | FileRow

export type TreeView = {
  list?: boolean // no folders
  byRepo?: boolean // a folded review: the repo first, then the ticket
  closed?: ReadonlySet<string> // the ids of the closed rows
}

const { compare } = new Intl.Collator(undefined, { numeric: true })
const stem = (name: string): string => name.split('.', 1)[0] ?? ''

// "a9.go" comes before "a10.go", and "a.go" before "a_test.go".
const byName = (a: { name: string }, b: { name: string }): number =>
  compare(stem(a.name), stem(b.name)) || compare(a.name, b.name)

function groupBy(files: ReviewFile[], of: (f: ReviewFile) => string): [string, ReviewFile[]][] {
  const groups = new Map<string, ReviewFile[]>()
  for (const f of files) groups.set(of(f), [...(groups.get(of(f)) ?? []), f])
  return [...groups]
}

const dirOf = (f: ReviewFile): string => f.path.slice(0, f.path.lastIndexOf('/') + 1)

// The deepest folder that holds all the files, for example "a/b/".
function commonDir(files: ReviewFile[]): string {
  let dir = files[0] ? dirOf(files[0]) : ''
  while (!files.every((f) => f.path.startsWith(dir)))
    dir = dir.slice(0, dir.lastIndexOf('/', dir.length - 2) + 1)
  return dir
}

export function fileRows(files: ReviewFile[], summary: ReviewSummary, view: TreeView = {}): Row[] {
  const { key, parts, repos } = summary
  const rows: Row[] = []
  const levels: { kind: 'item' | 'repo'; of(f: ReviewFile): string }[] = [{ kind: 'repo', of: (f) => f.repo }]
  if (parts) levels[view.byRepo ? 'push' : 'unshift']({ kind: 'item', of: (f) => ownerOf(f, key) })

  // Adds the row of a group. It tells if the group is open.
  const head = (row: Omit<HeadRow, 'open'>): boolean => {
    const open = !view.closed?.has(row.id)
    rows.push({ ...row, open })
    return open
  }
  const addFiles = (some: ReviewFile[], depth: number) => {
    const named = some.map((file) => ({ name: file.path.slice(dirOf(file).length), file }))
    if (!view.list) named.sort(byName)
    for (const { name, file } of named) rows.push({ kind: 'file', id: fileID(file, key), name, depth, file })
  }
  // The folders of the files in dir, then its own files. A chain of folders with one child is one row.
  const addFolder = (some: ReviewFile[], dir: string, path: string, depth: number) => {
    const below = some.filter((f) => dirOf(f) !== dir)
    const folders = groupBy(below, (f) => f.path.slice(dir.length, f.path.indexOf('/', dir.length)))
      .map(([, inner]) => ({ inner, to: commonDir(inner), name: commonDir(inner).slice(dir.length, -1) }))
      .sort(byName)
    for (const { inner, to, name } of folders) {
      const id = `${path}/${to}`
      if (head({ kind: 'folder', id, name, depth, files: inner, uncommitted: false }))
        addFolder(inner, to, path, depth + 1)
    }
    addFiles(
      some.filter((f) => dirOf(f) === dir),
      depth,
    )
  }
  const addLevel = (some: ReviewFile[], at: number, path: string) => {
    const level = levels[at]
    if (!level) return view.list ? addFiles(some, at) : addFolder(some, '', path, at)
    for (const [name, inner] of groupBy(some, level.of)) {
      const id = `${path}/${name}`
      const uncommitted =
        at === levels.length - 1 &&
        repos.some(
          (r) =>
            r.dirty &&
            inner.some((f) => f.repo === r.name && (!parts || (r.item ?? key) === ownerOf(f, key))),
        )
      if (head({ kind: level.kind, id, name, depth: at, files: inner, uncommitted }))
        addLevel(inner, at + 1, id)
    }
  }
  addLevel(files, 0, '')
  return rows
}

// The files in the order of the rows. A closed row does not hide its files.
export const stepFiles = (files: ReviewFile[], summary: ReviewSummary, view: TreeView): ReviewFile[] =>
  fileRows(files, summary, { ...view, closed: new Set() }).flatMap((r) => (r.kind === 'file' ? [r.file] : []))

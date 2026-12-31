// The file panel of the code desk: the filters, and a tree or a list of the files.
import { useLayoutEffect, useRef, useState } from 'preact/hooks'
import type { ReviewComment, ReviewFile, ReviewSummary } from '../../api/wire/review'
import { reviewGroup, reviewView } from '../../shell/prefs'
import { setQuery } from '../../shell/router'
import { Button } from '../../ui/Button'
import { Icon } from '../../ui/Icon'
import { listKeys } from '../../ui/roving'
import { Segmented } from '../../ui/Segmented'
import { Select } from '../../ui/Select'
import { StatusGlyph } from '../../ui/StatusGlyph'
import { Tag } from '../../ui/Tag'
import { TextInput } from '../../ui/TextInput'
import {
  count,
  FILE_TYPES,
  type Filter,
  fileComments,
  filterFiles,
  readOf,
  type Shown,
  typeOf,
} from './model'
import { Counts } from './parts'
import { type FileRow, fileRows, type HeadRow } from './tree'

const STATUS_WORDS = { A: 'added', M: 'changed', D: 'deleted', R: 'renamed' }

const STATE_WORDS = {
  ready: 'ready',
  waiting: 'agent works',
  conflict: 'conflict',
  merged: 'merged',
}

const TYPE_LABELS: Record<Shown, string> = {
  A: 'New',
  M: 'Changed',
  D: 'Deleted',
  unread: 'Not read',
  read: 'Read',
}

const indent = (depth: number) => ({ '--in': String(depth) })

function NoteCount({ files, notes }: { files: ReviewFile[]; notes(f: ReviewFile): number }) {
  const n = files.reduce((sum, f) => sum + notes(f), 0)
  if (!n) return null
  return (
    <span class="rv-notes" title={count(n, 'note')}>
      <Icon name="note" />
      {n}
      <span class="sr"> {n === 1 ? 'note' : 'notes'}</span>
    </span>
  )
}

type RowProps = { tabbed: boolean; notes(f: ReviewFile): number }

function Head({
  row,
  state,
  tabbed,
  notes,
  toggle,
}: RowProps & { row: HeadRow; state: string | undefined; toggle(): void }) {
  return (
    <button
      type="button"
      class={`rv-row rv-fold ${row.kind}`}
      style={indent(row.depth)}
      aria-expanded={row.open}
      tabIndex={tabbed ? 0 : -1}
      title={row.name}
      onClick={toggle}
      onKeyDown={(e) => {
        if (e.key === (row.open ? 'ArrowLeft' : 'ArrowRight')) toggle()
      }}
    >
      <Icon name={row.open ? 'down' : 'right'} />
      <span class="cut">{row.name}</span>
      {state && <span class="s m">{state}</span>}
      {row.uncommitted && <Tag>uncommitted</Tag>}
      <span class="grow" />
      <NoteCount files={row.files} notes={notes} />
      <span class="k">
        {row.files.length}
        <span class="sr"> {row.files.length === 1 ? 'file' : 'files'}</span>
      </span>
    </button>
  )
}

type FileProps = RowProps & { row: FileRow; list: boolean; current: boolean; pick(): void }

function FileItem({ row, list, current, tabbed, notes, pick }: FileProps) {
  const { file } = row
  const dir = file.path.slice(0, -row.name.length - 1)
  return (
    <button
      type="button"
      class={`rv-row rv-file${file.status === 'D' ? ' gone' : ''}`}
      style={indent(row.depth)}
      data-fid={row.id}
      aria-current={current ? 'true' : undefined}
      tabIndex={tabbed ? 0 : -1}
      title={file.oldPath ? `${file.oldPath} → ${file.path}` : file.path}
      onClick={pick}
    >
      <span class={`rv-st ${file.status}`} aria-hidden="true">
        {file.status}
      </span>
      <span class="rv-name">
        <span class="cut">{row.name}</span>
        {list && dir && <span class="cut s m">{dir}</span>}
      </span>
      <span class="sr">, {STATUS_WORDS[file.status]}</span>
      <span class="grow" />
      {file.untracked && <Tag>untracked</Tag>}
      <NoteCount files={[file]} notes={notes} />
      {readOf(file) === 'read' && <StatusGlyph state="pass" label="Read" />}
      {file.viewedStale && <StatusGlyph state="warn" label="Changed since you read it" />}
      <Counts file={file} />
    </button>
  )
}

type ChipsProps = { label: string; types: readonly Shown[]; files: ReviewFile[]; hide: ReadonlySet<string> }

// Switches. An off switch has a line through its word, so the color is not the only signal.
function TypeChips({ label, types, files, hide }: ChipsProps) {
  const flip = (type: Shown) => {
    const next = hide.has(type) ? [...hide].filter((t) => t !== type) : [...hide, type]
    setQuery({ hide: next.join(',') || undefined })
  }
  return (
    <fieldset class="chips">
      <legend class="sr">{label}</legend>
      {types.map((type) => (
        <button
          key={type}
          type="button"
          class="rv-chip"
          aria-pressed={!hide.has(type)}
          onClick={() => flip(type)}
        >
          {type.length === 1 && (
            <span class={`rv-st ${type}`} aria-hidden="true">
              {type}
            </span>
          )}
          <span class="rv-word">{TYPE_LABELS[type]}</span>
          <span class="k">{files.filter((f) => typeOf(f) === type || readOf(f) === type).length}</span>
        </button>
      ))}
    </fieldset>
  )
}

type HeadProps = Pick<Props, 'files' | 'summary' | 'filter' | 'readable'> & { shown: number }

function PanelHead({ files, summary, filter, readable, shown }: HeadProps) {
  const repos = [...new Set(files.map((f) => f.repo))]
  const { search, repo, hide } = filter
  return (
    <>
      <div class="f">
        <h2 class="rv-title">Files</h2>
        <span class="k">{shown === files.length ? files.length : `${shown} of ${files.length}`}</span>
        <span class="grow" />
        <Segmented
          label="Show the files as"
          value={reviewView.value || 'tree'}
          options={[
            { value: 'tree', label: 'Tree' },
            { value: 'list', label: 'List' },
          ]}
          onChange={(v) => {
            reviewView.value = v as 'tree' | 'list'
          }}
        />
      </div>
      <div class="f">
        <TextInput
          type="search"
          aria-label="Search files"
          placeholder="Search files"
          class="grow"
          value={search}
          onInput={(e) => setQuery({ q: e.currentTarget.value || undefined })}
        />
        {repos.length > 1 && (
          <Select
            aria-label="Repo"
            value={repo}
            options={[{ value: '', label: 'All repos' }, ...repos.map((r) => ({ value: r, label: r }))]}
            onChange={(e) => setQuery({ repo: e.currentTarget.value || undefined })}
          />
        )}
      </div>
      {summary.parts && (
        <Segmented
          label="Group the files"
          value={reviewGroup.value || 'item'}
          options={[
            { value: 'item', label: 'By ticket' },
            { value: 'repo', label: 'By repo' },
          ]}
          onChange={(v) => {
            reviewGroup.value = v as 'item' | 'repo'
          }}
        />
      )}
      <TypeChips label="Show the types" types={FILE_TYPES} files={files} hide={hide} />
      {readable && (
        <TypeChips label="Show by read state" types={['unread', 'read']} files={files} hide={hide} />
      )}
    </>
  )
}

type Props = {
  files: ReviewFile[]
  comments: ReviewComment[]
  summary: ReviewSummary
  current: string | undefined // the file that the diff shows
  filter: Filter
  readable: boolean // the files have a read mark
  onPick(id: string): void
}

// A step to another file shows its row. Only the list scrolls.
function useShowCurrent(current: string | undefined) {
  const list = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const box = list.current
    const row = box?.querySelector('[aria-current]')
    if (!box || !row) return
    const at = row.getBoundingClientRect()
    const view = box.getBoundingClientRect()
    if (at.top < view.top) box.scrollTop -= view.top - at.top
    else if (at.bottom > view.bottom) box.scrollTop += at.bottom - view.bottom
  }, [current])
  return list
}

export function FileList({ files, comments, summary, current, filter, readable, onPick }: Props) {
  const [closed, setClosed] = useState<ReadonlySet<string>>(new Set())
  const box = useShowCurrent(current)
  const list = reviewView.value === 'list'
  const shown = filterFiles(files, filter)
  const rows = fileRows(shown, summary, {
    list,
    byRepo: reviewGroup.value === 'repo',
    // A search opens all rows, so each match shows.
    ...(filter.search ? {} : { closed }),
  })
  const toggle = (id: string) => {
    const next = new Set(closed)
    if (!next.delete(id)) next.add(id)
    setClosed(next)
  }
  // Tab goes to the current file, else to the first row.
  const tabbed = rows.some((r) => r.id === current) ? current : rows[0]?.id
  const notes = (f: ReviewFile) => fileComments(comments, f, summary.key).length
  const stateOf = (r: HeadRow) => {
    const part = r.kind === 'item' ? summary.parts?.find((p) => p.key === r.name) : undefined
    return part && STATE_WORDS[part.state]
  }
  return (
    <nav class="rv-files" aria-label="Files">
      <PanelHead files={files} summary={summary} filter={filter} readable={readable} shown={shown.length} />
      {shown.length === 0 && (
        <p class="f s m">
          No file matches.
          <Button small onClick={() => setQuery({ q: undefined, repo: undefined, hide: undefined })}>
            Clear the filters
          </Button>
        </p>
      )}
      {/* biome-ignore lint/a11y/noStaticElementInteractions: the arrows move between the buttons */}
      <div
        class="rv-list"
        ref={box}
        onKeyDown={(e) => listKeys(e, [...e.currentTarget.querySelectorAll<HTMLElement>('.rv-row')])}
      >
        <ul>
          {rows.map((row) => (
            <li key={`${row.kind}:${row.id}`}>
              {row.kind === 'file' ? (
                <FileItem
                  row={row}
                  list={list}
                  current={row.id === current}
                  tabbed={row.id === tabbed}
                  notes={notes}
                  pick={() => onPick(row.id)}
                />
              ) : (
                <Head
                  row={row}
                  state={stateOf(row)}
                  tabbed={row.id === tabbed}
                  notes={notes}
                  toggle={() => toggle(row.id)}
                />
              )}
            </li>
          ))}
        </ul>
      </div>
    </nav>
  )
}

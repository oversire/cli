// The file list of the code desk.
import type { ReviewComment, ReviewFile, ReviewSummary } from '../../api/wire/review'
import { setQuery } from '../../shell/router'
import { listKeys } from '../../ui/roving'
import { Select } from '../../ui/Select'
import { StatusGlyph } from '../../ui/StatusGlyph'
import { Tag } from '../../ui/Tag'
import { TextInput } from '../../ui/TextInput'
import { count, fileComments, fileGroups, fileID, filterFiles } from './model'

const STATUS_WORDS = { A: 'added', M: 'changed', D: 'deleted', R: 'renamed' }

type ItemProps = {
  file: ReviewFile
  id: string
  current: boolean
  tabbed: boolean
  notes: number
  pick(): void
}

function FileItem({ file, id, current, tabbed, notes, pick }: ItemProps) {
  const cut = file.path.lastIndexOf('/')
  return (
    <li>
      <button
        type="button"
        class="rv-file"
        data-fid={id}
        aria-current={current ? 'true' : undefined}
        tabIndex={tabbed ? 0 : -1}
        onClick={pick}
      >
        <span class="f">
          <span class="rv-st" title={STATUS_WORDS[file.status]} aria-hidden="true">
            {file.status}
          </span>
          <b class="cut">{file.path.slice(cut + 1)}</b>
          <span class="sr">, {STATUS_WORDS[file.status]}</span>
          <span class="grow" />
          {file.viewed && !file.viewedStale && <StatusGlyph state="pass" label="Read" />}
          {file.viewedStale && <StatusGlyph state="warn" label="Changed since you read it" />}
        </span>
        <span class="f s m">
          <span class="cut">{file.path.slice(0, Math.max(0, cut)) || file.repo}</span>
          <span class="grow" />
          {file.untracked && <Tag>untracked</Tag>}
          {notes > 0 && <Tag>{count(notes, 'note')}</Tag>}
          <span class="k">
            +{file.added} −{file.removed}
          </span>
        </span>
      </button>
    </li>
  )
}

type Props = {
  files: ReviewFile[]
  comments: ReviewComment[]
  summary: ReviewSummary
  current: string | undefined // the file that the diff shows
  search: string
  repo: string
  onPick(id: string): void
}

export function FileList({ files, comments, summary, current, search, repo, onPick }: Props) {
  const repos = [...new Set(files.map((f) => f.repo))]
  const shown = filterFiles(files, search, repo)
  // Tab goes to the current file, else to the first one.
  const first = shown[0] && fileID(shown[0], summary.key)
  const tabbed = shown.some((f) => fileID(f, summary.key) === current) ? current : first
  return (
    <nav class="rv-files" aria-label="Files">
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
      {shown.length === 0 && <p class="s m">No file matches.</p>}
      {/* biome-ignore lint/a11y/noStaticElementInteractions: the arrows move between the buttons */}
      <div
        class="rv-list"
        onKeyDown={(e) => listKeys(e, [...e.currentTarget.querySelectorAll<HTMLElement>('.rv-file')])}
      >
        {fileGroups(shown, summary).map((g) => (
          <section key={g.id} aria-label={g.id}>
            <h3 class="f">
              {g.id}
              {g.uncommitted && <Tag>uncommitted</Tag>}
            </h3>
            <ul>
              {g.files.map((f) => {
                const id = fileID(f, summary.key)
                return (
                  <FileItem
                    key={id}
                    id={id}
                    file={f}
                    current={id === current}
                    tabbed={id === tabbed}
                    notes={fileComments(comments, f, summary.key).length}
                    pick={() => onPick(id)}
                  />
                )
              })}
            </ul>
          </section>
        ))}
      </div>
    </nav>
  )
}

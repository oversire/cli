// The side column: the fields of the item and the cards of its epic, its merge, its worktree and its cleanup.
import { useState } from 'preact/hooks'
import { get } from '../../api/client'
import { useResource } from '../../api/resource'
import { canWrite, session } from '../../api/session'
import type { ReviewLinks, ReviewSummary } from '../../api/wire/review'
import type { WorktreeBinding } from '../../api/wire/store'
import type { ItemView } from '../../api/wire/work'
import { ask } from '../../ui/ask'
import { Box } from '../../ui/Box'
import { Button } from '../../ui/Button'
import { Chips } from '../../ui/Chips'
import { Facts } from '../../ui/Facts'
import { Link } from '../../ui/Link'
import { OpenIn } from '../../ui/OpenIn'
import { Section } from '../../ui/Section'
import { Select } from '../../ui/Select'
import { Status } from '../../ui/Status'
import { Tag } from '../../ui/Tag'
import { TextInput } from '../../ui/TextInput'
import { copy } from '../work-kit/ItemMenu'
import { age, dayTime } from '../work-kit/item'
import { epicList, type Label, type Person } from '../work-kit/reads'
import { StateMenu } from '../work-kit/StateMenu'
import { FieldMark } from '../work-kit/UnsentBoxes'
import { unsentAt } from '../work-kit/unsent'
import { run, useAction, useReview } from './data'

type Props = { item: ItemView; changed(): void }

// The data of worktree.lines that the card shows. It has no wire type.
type CleanupLine = { id: string; title: string; detail: string; safe: boolean; removable: boolean }

const option = (value: string, label = value) => ({ value, label })

const PRIORITIES = ['urgent', 'high', 'medium', 'low', 'none']

const capital = (s: string) => s.charAt(0).toUpperCase() + s.slice(1)

// A field that saves on Enter and when the focus leaves it.
function Edit({
  label,
  value,
  date,
  save,
}: {
  label: string
  value: string
  date?: boolean
  save(v: string): void
}) {
  if (!canWrite.value) return <span>{value || 'None'}</span>
  const commit = (input: HTMLInputElement) => {
    if (input.value.trim() !== value) save(input.value.trim())
  }
  return (
    <TextInput
      key={value}
      {...(date ? ({ type: 'date' } as const) : {})}
      aria-label={label}
      defaultValue={value}
      onBlur={(e) => commit(e.currentTarget)}
      onKeyDown={(e) => {
        if (e.key === 'Enter') commit(e.currentTarget)
      }}
    />
  )
}

function Assignee({ item, changed }: Props) {
  const list = useAction<Person[]>('project.people', { project: item.project }, []).data.value
  const names = item.assignees.join(', ')
  if (!canWrite.value || !list) return <span>{names || 'None'}</span>
  return (
    <Select
      aria-label="Assignee"
      value={list.find((p) => p.name === item.assignees[0])?.id ?? ''}
      title={names}
      onChange={(e) => {
        const id = e.currentTarget.value
        void run('item.assign', { key: item.key, people: id ? [id] : [] }, changed)
      }}
      options={[option('', 'No assignee'), ...list.map((p) => option(p.id, p.name))]}
    />
  )
}

function Labels({ item, changed }: Props) {
  const list = useAction<Label[]>('project.labels', { project: item.project }, []).data.value
  const [open, setOpen] = useState(false)
  return (
    <div class="it-form">
      <div class="f it-wrap">
        {item.labels.map((l) => (
          <Tag key={l}>{l}</Tag>
        ))}
        {!item.labels.length && <span>None</span>}
        {canWrite.value && !!list?.length && (
          <Button small kind="ghost" aria-expanded={open} onClick={() => setOpen(!open)}>
            Change labels
          </Button>
        )}
      </div>
      {open && list && (
        <Chips
          label="Labels"
          value={item.labels}
          options={list.map((l) => option(l.name))}
          onChange={(next) => void run('item.setLabels', { key: item.key, labels: next }, changed)}
        />
      )}
    </div>
  )
}

function useBinding(key: string): WorktreeBinding | undefined {
  return useResource(
    `item.binding:${key}`,
    (signal) => get<{ bindings: WorktreeBinding[] }>('/v1/worktree-bindings', { query: { key }, signal }),
    ['state/store'],
  ).data.value?.bindings[0]
}

function Fields({ item, changed }: Props) {
  const { key } = item
  const binding = useBinding(key)
  const edit = (field: string) => (value: string) =>
    void run('item.edit', { key, [field]: value || 'none' }, changed)
  const priority = (item.priority ?? 'none').toLowerCase()
  return (
    <Facts
      items={[
        {
          term: 'State',
          value: (
            <>
              <StateMenu item={item} changed={changed} />
              <FieldMark unsent={item.unsent} field="status" />
            </>
          ),
        },
        {
          term: 'Epic',
          value: (
            <>
              {item.epicInfo ? (
                <Link to={`epic/${item.project}/${encodeURIComponent(item.epicInfo.id)}`}>
                  {item.epicInfo.title}
                </Link>
              ) : (
                'None'
              )}
              <FieldMark unsent={item.unsent} field="epic" />
            </>
          ),
        },
        // The list shows the parent only while the tracker does not have it.
        ...(unsentAt(item.unsent, 'parent')
          ? [
              {
                term: 'Parent',
                value: (
                  <>
                    {item.parent ? <Link to={`item/${item.parent}`}>{item.parent}</Link> : 'None'}
                    <FieldMark unsent={item.unsent} field="parent" />
                  </>
                ),
              },
            ]
          : []),
        {
          term: 'Priority',
          value: (
            <>
              {canWrite.value ? (
                <Select
                  aria-label="Priority"
                  value={priority}
                  onChange={(e) =>
                    void run('item.setPriority', { key, priority: e.currentTarget.value }, changed)
                  }
                  options={PRIORITIES.map((p) => option(p, capital(p)))}
                />
              ) : (
                capital(priority)
              )}
              <FieldMark unsent={item.unsent} field="priority" />
            </>
          ),
        },
        {
          term: 'Size',
          value: (
            <>
              <Edit label="Size" value={item.estimate ?? ''} save={edit('estimate')} />
              <FieldMark unsent={item.unsent} field="estimate" />
            </>
          ),
        },
        {
          term: 'Start date',
          value: (
            <>
              <Edit label="Start date" date value={day(item.startDate)} save={edit('startDate')} />
              <FieldMark unsent={item.unsent} field="startDate" />
            </>
          ),
        },
        {
          term: 'Due date',
          value: (
            <>
              <Edit label="Due date" date value={day(item.dueDate)} save={edit('dueDate')} />
              <FieldMark unsent={item.unsent} field="dueDate" />
            </>
          ),
        },
        {
          term: 'Areas',
          value: (
            <Edit
              label="Areas, with commas"
              value={(item.areas ?? []).join(', ')}
              save={(v) =>
                void run('item.setAreas', { key, areas: v.split(/[\s,]+/).filter(Boolean) }, changed)
              }
            />
          ),
        },
        {
          term: 'Assignee',
          value: (
            <>
              <Assignee item={item} changed={changed} />
              <FieldMark unsent={item.unsent} field="assignees" />
            </>
          ),
        },
        {
          term: 'Labels',
          value: (
            <>
              <Labels item={item} changed={changed} />
              <FieldMark unsent={item.unsent} field="labels" />
            </>
          ),
        },
        { term: 'Branch', value: <span class="k">{binding?.branch || 'None'}</span> },
        { term: 'Changed', value: `${age(item.updatedAt, new Date())} ago` },
      ]}
    />
  )
}

const day = (at: string | undefined) => at?.slice(0, 10) ?? ''

function Epic({ item }: { item: ItemView }) {
  const epic = item.epicInfo
  const rows = useResource(
    `item.epics:${item.project}`,
    (signal) => epicList({ project: item.project }, signal),
    ['state/feed'],
  ).data.value
  if (!epic) return null
  const next = rows?.find((e) => e.id === epic.id)?.next.find((k) => k !== item.key)
  return (
    <Section title="Epic">
      <Box>
        <p>
          <Link to={`epic/${item.project}/${encodeURIComponent(epic.id)}`}>{epic.title}</Link>
        </p>
        <p class="s m">
          {epic.done} of {epic.total} done
          {epic.targetDate ? `, due ${day(epic.targetDate)}` : ''}
        </p>
        {next && (
          <p class="s">
            Next in the epic: <Link to={`item/${next}`}>{next}</Link>
          </p>
        )}
      </Box>
    </Section>
  )
}

function Landed({ item }: { item: ItemView }) {
  const summary: ReviewSummary | undefined = useReview(item.key, 'code').data.value?.summary
  if (!summary?.landed?.length && !summary?.prs?.length) return null
  return (
    <Section title="Landed">
      <Box>
        {summary.landed?.map((r) => (
          <p key={r.name} class="s">
            <b>{r.name}</b> {r.commits} commits on {r.base}
            {r.pushed ? '' : ', not pushed'}
          </p>
        ))}
        {summary.prs?.map((p) => (
          <p key={p.url} class="s">
            <a href={p.url} target="_blank" rel="noopener noreferrer">
              {p.repo} #{p.number}
            </a>{' '}
            {p.state}
          </p>
        ))}
        {summary.mergedAt && <p class="s m">Merged {dayTime(summary.mergedAt)}</p>}
        <p class="s">
          <Link to={`item/${item.key}/changes`}>Open the changes</Link>
        </p>
      </Box>
    </Section>
  )
}

const folder = (b: WorktreeBinding) => (b.group.startsWith('/') ? b.group : `${b.root}/${b.group}`)

function Worktree({ item, changed }: Props) {
  const binding = useBinding(item.key)
  const links = useResource(
    `item.links:${item.key}`,
    (signal) =>
      get<ReviewLinks>(`/v1/reviews/${encodeURIComponent(item.key)}/links`, { signal }).catch(() => null),
    ['state/reviews'],
  ).data.value
  const [path, setPath] = useState<string>()
  const link = async () => {
    const ok = await run('item.bindWorktree', { key: item.key, worktree: path?.trim() }, changed)
    if (ok) setPath(undefined)
  }
  return (
    <Section title="Worktree">
      <Box>
        {binding ? (
          <>
            <p class="k">{folder(binding)}</p>
            <p class="s m">
              On {binding.machine}, branch {binding.branch}
              {binding.parent ? `, the group of ${binding.parent}` : ''}
            </p>
          </>
        ) : (
          <p class="s m">No worktree. The work makes it.</p>
        )}
        <div class="f it-wrap">
          {binding && (
            <Button small onClick={() => void copy(folder(binding))}>
              Copy the path
            </Button>
          )}
          {binding && binding.machine === session.value?.machine && <OpenIn target={{ key: item.key }} />}
          {links?.changes.map((c) => (
            <a key={c.url} class="btn sm" href={c.url} target="_blank" rel="noopener noreferrer">
              {c.title}
            </a>
          ))}
          {canWrite.value && path === undefined && (
            <Button small kind="ghost" onClick={() => setPath('')}>
              Link a folder
            </Button>
          )}
        </div>
        {path !== undefined && (
          <form
            class="it-form"
            onSubmit={(e) => {
              e.preventDefault()
              void link()
            }}
          >
            <TextInput
              aria-label="The path of the folder"
              placeholder="Path of the folder"
              value={path}
              required
              onInput={(e) => setPath(e.currentTarget.value)}
            />
            <div class="f">
              <Button type="submit" small kind="main" disabled={!path.trim()}>
                Link
              </Button>
              <Button small kind="ghost" onClick={() => setPath(undefined)}>
                Cancel
              </Button>
            </div>
          </form>
        )}
      </Box>
    </Section>
  )
}

function Cleanup({ item, changed }: Props) {
  const read = useAction<{ items: Record<string, CleanupLine[]> }>('worktree.lines', { key: item.key }, [
    'state/store',
  ])
  const lines = read.data.value?.items[item.key] ?? []
  if (!lines.length) return null
  const safe = lines.filter((l) => l.safe && l.removable)
  const clean = async () => {
    const body = safe.map((l) => l.title).join(', ')
    if (!(await ask({ title: `Clean up ${item.key}`, body, yes: 'Clean up', risk: true }))) return
    const ran = await run('worktree.remove', { key: item.key, lines: safe.map((l) => l.id) }, changed)
    if (ran) void read.reload()
  }
  return (
    <Section title="Cleanup">
      <Box>
        <ul class="it-list">
          {lines.map((l) => (
            <li key={l.id}>
              <Status state={l.safe ? 'pass' : 'warn'}>{l.safe ? 'Safe' : 'Look'}</Status> {l.title}
              {l.detail && <p class="s m">{l.detail}</p>}
            </li>
          ))}
        </ul>
        {canWrite.value && safe.length > 0 && (
          <Button small onClick={() => void clean()}>
            Clean up
          </Button>
        )}
      </Box>
    </Section>
  )
}

// The facts of a deleted ticket, with no control.
function Kept({ item }: { item: ItemView }) {
  return (
    <aside class="it-side" aria-label="Details">
      <Facts
        items={[
          { term: 'State', value: item.status ?? 'None' },
          {
            term: 'Epic',
            value: item.epicInfo ? (
              <Link to={`epic/${item.project}/${encodeURIComponent(item.epicInfo.id)}`}>
                {item.epicInfo.title}
              </Link>
            ) : (
              'None'
            ),
          },
          { term: 'Priority', value: capital(item.priority ?? 'none') },
          { term: 'Assignee', value: item.assignees.join(', ') || 'None' },
          { term: 'Labels', value: item.labels.join(', ') || 'None' },
          { term: 'Changed', value: `${age(item.updatedAt, new Date())} ago` },
        ]}
      />
    </aside>
  )
}

export function Side({ item, changed }: Props) {
  if (item.deleted) return <Kept item={item} />
  return (
    <aside class="it-side" aria-label="Details">
      <Fields item={item} changed={changed} />
      <Epic item={item} />
      <Landed item={item} />
      <Worktree item={item} changed={changed} />
      <Cleanup item={item} changed={changed} />
    </aside>
  )
}

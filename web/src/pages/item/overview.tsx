// The Overview tab: where the item stands, its text, its relations, links, files and comments, and the side column.
import { useEffect, useState } from 'preact/hooks'
import type { RelationKind } from '../../api/wire/actions'
import type { ItemAttachment, ItemView } from '../../api/wire/work'
import type { RouteProps } from '../../shell/registry'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { FileLink } from '../../ui/FileLink'
import { IconButton } from '../../ui/IconButton'
import { Link } from '../../ui/Link'
import { useKeptFocus } from '../../ui/roving'
import { Section } from '../../ui/Section'
import { Select } from '../../ui/Select'
import { Status } from '../../ui/Status'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { io } from '../work-kit/ItemMenu'
import { write } from '../work-kit/state'
import { FieldMark } from '../work-kit/UnsentBoxes'
import { canChange, readAt, run, useItem, writable } from './data'
import { compact } from './model'
import { Side } from './side'
import { Stand } from './stand'
import { Comments, Description } from './text'

type Props = { item: ItemView; changed(): void }

const KINDS: Record<RelationKind, string> = {
  blockedBy: 'Blocked by',
  blocks: 'Blocks',
  relatesTo: 'Relates to',
  duplicate: 'Duplicate of',
}

function AddRelation({ item, changed }: Props) {
  const [kind, setKind] = useState<RelationKind>('blockedBy')
  const [other, setOther] = useState('')
  return (
    <form
      class="f it-wrap"
      onSubmit={async (e) => {
        e.preventDefault()
        if (await run('item.relate', { key: item.key, kind, other: other.trim() }, changed)) setOther('')
      }}
    >
      <Select
        aria-label="Kind of the relation"
        value={kind}
        onChange={(e) => setKind(e.currentTarget.value as RelationKind)}
        options={Object.entries(KINDS).map(([value, label]) => ({ value, label }))}
      />
      <TextInput
        aria-label="Key of the other item"
        placeholder="Key, for example CAR-12"
        value={other}
        required
        onInput={(e) => setOther(e.currentTarget.value)}
      />
      <Button type="submit" small disabled={!other.trim()}>
        Add relation
      </Button>
    </form>
  )
}

function Relations({ item, changed }: Props) {
  if (!item.relations?.length && !writable(item)) return null
  return (
    <Section title="Relations" mark={<FieldMark unsent={item.unsent} field="relations" />}>
      <ul class="it-list">
        {item.relations?.map((r) => (
          <li key={`${r.kind}:${r.key}`} class="f it-wrap">
            <Status state={r.done ? 'pass' : 'wait'}>
              {KINDS[r.kind]}
              {r.done ? ', done' : ''}
            </Status>
            <Link to={`item/${r.key}`}>
              {r.key} {r.title}
            </Link>
            <span class="grow" />
            {writable(item) && (
              <IconButton
                small
                icon="x"
                label={`Remove the relation to ${r.key}`}
                onClick={() => {
                  const args = { key: item.key, kind: r.kind, other: r.key, remove: true }
                  void run('item.relate', args, changed)
                }}
              />
            )}
          </li>
        ))}
      </ul>
      {writable(item) && <AddRelation item={item} changed={changed} />}
    </Section>
  )
}

async function removeLink(key: string, url: string, changed: () => void): Promise<void> {
  if (!(await write(io, 'item.removeLink', { key, url }))) return
  const undo = () => void run('item.link', { key, url }, changed)
  toast({ title: 'The link is removed', actions: [{ label: 'Undo', run: undo }] })
  changed()
}

function Links({ item, changed }: Props) {
  const [url, setURL] = useState('')
  const kept = useKeptFocus<HTMLUListElement>('li', 'button')
  if (!item.links?.length && !writable(item)) return null
  return (
    <Section title="Links" mark={<FieldMark unsent={item.unsent} field="links" />}>
      <ul class="it-list" {...kept}>
        {item.links?.map((l) => (
          <li key={l} class="f it-wrap">
            <a href={l} target="_blank" rel="noopener noreferrer">
              {l}
            </a>
            <span class="grow" />
            {canChange(item, 'linkRemove') && (
              <IconButton
                small
                icon="x"
                label={`Remove the link ${l}`}
                onClick={() => void removeLink(item.key, l, changed)}
              />
            )}
          </li>
        ))}
      </ul>
      {writable(item) && (
        <form
          class="f it-wrap"
          onSubmit={async (e) => {
            e.preventDefault()
            if (await run('item.link', { key: item.key, url: url.trim() }, changed)) setURL('')
          }}
        >
          <TextInput
            type="url"
            aria-label="Address of the link"
            placeholder="https://"
            value={url}
            required
            onInput={(e) => setURL(e.currentTarget.value)}
          />
          <Button type="submit" small disabled={!url.trim()}>
            Add link
          </Button>
        </form>
      )}
    </Section>
  )
}

// The address of a file is signed and gets old.
const OLD_MS = 30 * 60_000

async function removeFile(key: string, file: ItemAttachment, changed: () => void): Promise<void> {
  const title = `Delete ${file.name}?`
  if (!(await ask({ title, body: 'The file goes out of this ticket.', yes: 'Delete', risk: true }))) return
  if (!(await write(io, 'item.removeAttachment', { key, id: file.id }))) return
  toast({ title: 'The file is deleted', state: 'pass' })
  changed()
}

// The list goes away with its last file, so it keeps the focus itself.
function Files({ item, changed }: Props) {
  const kept = useKeptFocus<HTMLUListElement>('li', 'button')
  return (
    <ul class="it-list" {...kept}>
      {item.attachments?.map((f) => (
        <li key={f.id} class="f it-wrap">
          {f.url ? <FileLink name={f.name} url={f.url} /> : <span>{f.name}</span>}
          <span class="s m">{compact(f.size)}B</span>
          <span class="grow" />
          {canChange(item, 'attachmentRemove') && (
            <IconButton
              small
              icon="x"
              label={`Delete ${f.name}`}
              onClick={() => void removeFile(item.key, f, changed)}
            />
          )}
        </li>
      ))}
    </ul>
  )
}

function Attachments({ item, changed }: Props) {
  const files = item.attachments
  useEffect(() => {
    const due = (readAt.get(item.key) ?? Date.now()) + OLD_MS
    const timer = setTimeout(changed, Math.max(0, due - Date.now()))
    return () => clearTimeout(timer)
  }, [item])
  if (!files?.length) return null
  return (
    <Section title="Attachments" count={files.length} mark={<FieldMark unsent={item.unsent} field="files" />}>
      <Files item={item} changed={changed} />
    </Section>
  )
}

export function OverviewTab({ params }: RouteProps) {
  const read = useItem(params.key ?? '')
  const item = read.data.value
  if (!item) return null
  const changed = () => void read.reload()
  return (
    <div class="it-cols">
      <div class="it-main">
        {!item.deleted && <Stand item={item} />}
        <Description item={item} changed={changed} />
        <Relations item={item} changed={changed} />
        <Links item={item} changed={changed} />
        <Attachments item={item} changed={changed} />
        <Comments item={item} changed={changed} />
      </div>
      <Side item={item} changed={changed} />
    </div>
  )
}

// The tabs "Steps" and "Items" of an epic.
import { useState } from 'preact/hooks'
import { useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { EpicView, ItemRow } from '../../api/wire/work'
import { setQuery } from '../../shell/router'
import { Button } from '../../ui/Button'
import { Checkbox } from '../../ui/Checkbox'
import { Dialog } from '../../ui/Dialog'
import { Field } from '../../ui/Field'
import { Loaded } from '../../ui/Loaded'
import { Pane } from '../../ui/Pane'
import { Row, Rows } from '../../ui/Rows'
import { Tag } from '../../ui/Tag'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { ItemMenu, io } from '../work-kit/ItemMenu'
import { filterRows } from '../work-kit/item'
import { itemList } from '../work-kit/reads'
import { write } from '../work-kit/state'
import { UnsentMark } from '../work-kit/UnsentBoxes'
import { type Body, withEpic } from './body'
import { memberGlyph } from './model'

export const Steps = withEpic(function StepsBody({ view }) {
  if (!view.steps.length) return <p class="empty">No steps.</p>
  const status = new Map(view.members.map((m) => [m.key, m.status]))
  return (
    <Rows label="Steps" cols="member">
      {view.steps.map((s) => {
        const waits = s.waitsOnStep ? `step ${s.waitsOnStep}` : s.waitsOnKey
        return (
          <Row
            key={s.key}
            id={s.key}
            to={`item/${s.key}`}
            title={`${s.number}. ${s.title}`}
            k={s.key}
            state={memberGlyph(s.state)}
            sub={waits && `Waits on ${waits}`}
            end={s.critical && <Tag>Critical path</Tag>}
            actions={null}
            cells={[<span class="fact">{status.get(s.key)}</span>]}
          />
        )
      })}
    </Rows>
  )
})

const useItems = (project: string, group?: string) =>
  useResource(
    `epic-items:${project}:${group ?? ''}`,
    (signal) => itemList({ project, limit: 200, ...(group && { group }) }, signal),
    ['state/feed'],
  )

// The open items of the project that are not in the epic.
function AddDialog({ view, reload, close }: Pick<Body, 'view' | 'reload'> & { close(): void }) {
  const items = useItems(view.project, 'todo,progress,review,blocked')
  const [text, setText] = useState('')
  const [picked, setPicked] = useState<string[]>([])
  const add = async () => {
    const r = await write(io, 'epic.addItems', { project: view.project, epic: view.id, keys: picked })
    if (!r) return
    toast({ title: r.summary })
    reload()
    close()
  }
  const free = (rows: ItemRow[]) =>
    filterRows(rows, { text }).filter((i) => !view.members.some((m) => m.key === i.key))
  return (
    <Dialog title="Add items" width={640} onClose={close}>
      <Field label="Find" hint="A key, a title or a label.">
        <TextInput value={text} onInput={(e) => setText(e.currentTarget.value)} />
      </Field>
      <div class="epic-pick">
        <Loaded of={items}>
          {(list) => (
            <>
              {free(list.items).map((i) => (
                <Checkbox
                  key={i.key}
                  label={`${i.key} ${i.title}${i.epic ? ' (in an epic)' : ''}`}
                  checked={picked.includes(i.key)}
                  onChange={(on) => setPicked(on ? [...picked, i.key] : picked.filter((k) => k !== i.key))}
                />
              ))}
              {list.total > list.items.length && <p class="s m">The list shows {list.items.length} items.</p>}
            </>
          )}
        </Loaded>
      </div>
      <div class="f end">
        <Button kind="ghost" onClick={close}>
          Cancel
        </Button>
        <Button kind="main" disabled={!picked.length} onClick={() => void add()}>
          Add {picked.length || ''}
        </Button>
      </div>
    </Dialog>
  )
}

async function takeOut(view: EpicView, key: string, reload: () => void): Promise<void> {
  const keys = [key]
  if (!(await write(io, 'epic.removeItems', { project: view.project, keys }))) return
  reload()
  const undo = async () => {
    if (await write(io, 'epic.addItems', { project: view.project, epic: view.id, keys })) reload()
  }
  toast({ title: `${key} is not in the epic`, actions: [{ label: 'Undo', run: () => void undo() }] })
}

export const Items = withEpic(function ItemsBody({ view, query, reload }) {
  const [adding, setAdding] = useState(false)
  // The item list has the facts that the item menu needs.
  const items = useItems(view.project)
  const known = new Map(items.data.value?.items.map((i) => [i.key, i]))
  const text = query.get('q') ?? ''
  const members = view.members.filter((m) =>
    `${m.key} ${m.title}`.toLowerCase().includes(text.trim().toLowerCase()),
  )
  return (
    <>
      <div class="tools">
        <TextInput
          type="search"
          aria-label="Filter the items"
          placeholder="Filter the items"
          value={text}
          onInput={(e) => setQuery({ q: e.currentTarget.value || undefined })}
        />
        <span class="grow" />
        {canWrite.value && <Button onClick={() => setAdding(true)}>Add items</Button>}
      </div>
      <Pane keys={members.map((m) => m.key)}>
        {members.length ? (
          <Rows label="Items" cols="member">
            {members.map((m) => {
              const item = known.get(m.key)
              return (
                <Row
                  key={m.key}
                  id={m.key}
                  to={`item/${m.key}`}
                  title={m.title}
                  k={m.key}
                  state={memberGlyph(m.state)}
                  actions={
                    <>
                      {canWrite.value && (
                        <Button small onClick={() => void takeOut(view, m.key, reload)}>
                          Take out
                        </Button>
                      )}
                      {item && <ItemMenu item={item} changed={reload} />}
                    </>
                  }
                  end={!!item?.unsent?.count && <UnsentMark tracker={item.unsent.tracker} />}
                  cells={[<span class="fact">{m.status}</span>]}
                />
              )
            })}
          </Rows>
        ) : (
          <p class="empty">{view.members.length ? 'No item matches.' : 'This epic has no items.'}</p>
        )}
      </Pane>
      {adding && <AddDialog view={view} reload={reload} close={() => setAdding(false)} />}
    </>
  )
})

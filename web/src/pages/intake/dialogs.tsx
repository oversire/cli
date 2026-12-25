// The dialogs of the intake page: merge into an item, and a new intake item.
import { useState } from 'preact/hooks'
import type { IntakeRow } from '../../api/wire/intake'
import type { ItemList } from '../../api/wire/work'
import { Button } from '../../ui/Button'
import { Dialog } from '../../ui/Dialog'
import { Field } from '../../ui/Field'
import { Loaded } from '../../ui/Loaded'
import { Select } from '../../ui/Select'
import { TextArea } from '../../ui/TextArea'
import { TextInput } from '../../ui/TextInput'
import { openItems, projects, run, useLive } from './data'
import { PRIORITIES } from './triage'

type MergeProps = {
  row: IntakeRow
  like: string | undefined // the duplicate that the Enhance found
  onPick(key: string): void
  onClose(): void
}

export function MergeDialog({ row, like, onPick, onClose }: MergeProps) {
  const items = useLive(openItems(row.project))
  const [text, setText] = useState('')
  const matches = (data: ItemList) => {
    const q = text.trim().toLowerCase()
    return data.items
      .filter((i) => i.key !== row.key && `${i.key} ${i.title}`.toLowerCase().includes(q))
      .sort((a, b) => Number(b.key === like) - Number(a.key === like))
      .slice(0, 20)
  }
  return (
    <Dialog title="Merge into an item" onClose={onClose}>
      <TextInput
        type="search"
        aria-label="Filter the items"
        placeholder="Key or title"
        value={text}
        onInput={(e) => setText(e.currentTarget.value)}
      />
      <Loaded of={items}>
        {(data) => (
          <ul class="rows intake-pick" aria-label="Items">
            {matches(data).map((i) => (
              <li class="row" key={i.key}>
                <button type="button" class="lk cut" onClick={() => onPick(i.key)}>
                  {i.title}
                </button>
                <span class="grow" />
                {i.key === like && <span class="tag">suggested</span>}
                <span class="k">{i.key}</span>
              </li>
            ))}
          </ul>
        )}
      </Loaded>
      <div class="f end">
        <Button kind="ghost" onClick={onClose}>
          Cancel
        </Button>
      </div>
    </Dialog>
  )
}

type NewProps = { onMade(project: string, id: string): void; onClose(): void }

export function NewItemDialog({ onMade, onClose }: NewProps) {
  const read = useLive(projects())
  const [form, setForm] = useState({ project: '', title: '', body: '', priority: 'none' })
  const [busy, setBusy] = useState(false)
  const set = (patch: Partial<typeof form>) => setForm({ ...form, ...patch })
  const withIntake = (read.data.value?.projects ?? []).filter((p) => p.intake)
  const project = form.project || (withIntake[0]?.key ?? '')

  const create = async () => {
    setBusy(true)
    const done = await run({
      id: 'intake.create',
      args: {
        project,
        title: form.title.trim(),
        ...(form.body.trim() ? { body: form.body } : {}),
        ...(form.priority === 'none' ? {} : { priority: form.priority }),
      },
    })
    setBusy(false)
    if (done) onMade(project, (done.data as { intake: { id: string } }).intake.id)
  }

  return (
    <Dialog title="New intake item" width={560} onClose={onClose}>
      <form
        class="intake-edit"
        onSubmit={(e) => {
          e.preventDefault()
          void create()
        }}
      >
        <Field label="Project">
          <Select
            value={project}
            options={withIntake.map((p) => ({ value: p.key, label: p.name }))}
            onChange={(e) => set({ project: e.currentTarget.value })}
          />
        </Field>
        <Field label="Title">
          <TextInput
            autoFocus
            required
            value={form.title}
            onInput={(e) => set({ title: e.currentTarget.value })}
          />
        </Field>
        <Field label="Description" hint="Markdown">
          <TextArea rows={8} value={form.body} onInput={(e) => set({ body: e.currentTarget.value })} />
        </Field>
        <Field label="Priority">
          <Select
            value={form.priority}
            options={PRIORITIES.map((p) => ({ value: p, label: p }))}
            onChange={(e) => set({ priority: e.currentTarget.value })}
          />
        </Field>
        <div class="f end">
          <Button kind="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button kind="main" type="submit" disabled={busy || !project}>
            Create
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

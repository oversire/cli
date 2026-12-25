import { useState } from 'preact/hooks'
import { useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import { Button } from '../../ui/Button'
import { Dialog } from '../../ui/Dialog'
import { Field } from '../../ui/Field'
import { Select } from '../../ui/Select'
import { TextArea } from '../../ui/TextArea'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { io } from './ItemMenu'
import { projectList } from './reads'
import { write } from './state'
import './work-kit.css'

type Props = {
  project?: string
  onClose(): void
  made(project: string, id: string): void
}

export function NewEpic({ project = '', onClose, made }: Props) {
  const [d, setDraft] = useState({
    project: project.toUpperCase(),
    title: '',
    goal: '',
    startDate: '',
    targetDate: '',
  })
  const set = (patch: Partial<typeof d>) => setDraft((old) => ({ ...old, ...patch }))
  const [busy, setBusy] = useState(false)
  const projects = useResource('project.list', projectList, { mirror: true })
  const ready = !busy && canWrite.value && Boolean(d.project && d.title.trim())

  const submit = async () => {
    if (!ready) return
    setBusy(true)
    const r = await write(io, 'epic.create', {
      project: d.project,
      title: d.title.trim(),
      ...(d.goal && { goal: d.goal }),
      ...(d.startDate && { startDate: d.startDate }),
      ...(d.targetDate && { targetDate: d.targetDate }),
    })
    setBusy(false)
    if (!r) return
    toast({ title: r.summary })
    made(d.project, (r.data as { id: string }).id)
  }

  return (
    <Dialog title="New epic" width={560} onClose={onClose}>
      <form
        class="dg-form"
        onSubmit={(e) => {
          e.preventDefault()
          void submit()
        }}
      >
        <Field label="Title">
          <TextInput value={d.title} required onInput={(e) => set({ title: e.currentTarget.value })} />
        </Field>
        <Field label="Goal" hint="Markdown.">
          <TextArea rows={6} value={d.goal} onInput={(e) => set({ goal: e.currentTarget.value })} />
        </Field>
        <Field label="Project">
          <Select
            value={d.project}
            required
            onChange={(e) => set({ project: e.currentTarget.value })}
            options={[
              { value: '', label: 'Select a project' },
              ...(projects.data.value?.projects ?? []).map((p) => ({
                value: p.identifier,
                label: `${p.identifier}: ${p.name}`,
              })),
            ]}
          />
        </Field>
        <Field label="Start">
          <TextInput
            type="date"
            value={d.startDate}
            onInput={(e) => set({ startDate: e.currentTarget.value })}
          />
        </Field>
        <Field label="Target">
          <TextInput
            type="date"
            value={d.targetDate}
            onInput={(e) => set({ targetDate: e.currentTarget.value })}
          />
        </Field>
        <div class="f end">
          <Button kind="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" kind="main" disabled={!ready}>
            Create epic
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

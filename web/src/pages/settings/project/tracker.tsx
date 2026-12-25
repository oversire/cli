// The sections of the tracker: a change here is for everyone.
import { useState } from 'preact/hooks'
import type { Resource } from '../../../api/resource'
import type { ProjectTrackerSettings, TrackerStatus } from '../../../api/wire/project-look'
import { Button } from '../../../ui/Button'
import { Loaded } from '../../../ui/Loaded'
import { SettingRow } from '../frame/SettingRow'
import { run, useProjectRead } from './data'
import { CATEGORIES, type Draft, draftFields, edit, editFeature, labelColor, type SectionId } from './model'
import { CanWrite, EditInTracker, type SectionProps, SelectRow, SwitchRow, TextRow } from './parts'

type Props = SectionProps & { section: SectionId; settings: Resource<ProjectTrackerSettings> }

type FormProps = SectionProps & {
  saved: ProjectTrackerSettings
  draft: Draft
  change(next: Draft): void
}

function Fixed({ label, value }: { label: string; value: string }) {
  return (
    <div class="fr">
      <div class="grow">{label}</div>
      <span>{value}</span>
    </div>
  )
}

function General({ saved, draft, change }: FormProps) {
  const can = (field: string) => saved.editable.includes(field)
  const people = saved.members.map((m) => ({ value: m.person.id, label: m.person.name }))
  const person = (field: 'lead' | 'defaultAssignee', label: string) => {
    const current = saved[field]
    if (!can(field)) return current && <Fixed label={label} value={current.name} />
    const id = draft[field] === undefined ? (current?.id ?? '') : (draft[field] ?? '')
    return (
      <SelectRow
        label={label}
        value={id}
        options={[{ value: '', label: 'None' }, ...people]}
        onChange={(v) => change(edit(draft, saved, field, v || null))}
      />
    )
  }
  const visibility = draft.visibility ?? saved.visibility
  return (
    <div class="fm">
      {can('name') ? (
        <TextRow
          label="Name"
          value={draft.name ?? saved.name}
          onSave={(v) => change(edit(draft, saved, 'name', v || saved.name))}
        />
      ) : (
        <Fixed label="Name" value={saved.name} />
      )}
      {can('description') ? (
        <TextRow
          label="Description"
          lines={4}
          value={draft.description ?? saved.description ?? ''}
          onSave={(v) => change(edit(draft, saved, 'description', v))}
        />
      ) : (
        saved.description && <Fixed label="Description" value={saved.description} />
      )}
      {person('lead', 'Project lead')}
      {person('defaultAssignee', 'Default assignee')}
      {visibility &&
        (can('visibility') ? (
          <SelectRow
            label="Visibility"
            value={visibility}
            options={[
              { value: 'public', label: 'Public' },
              { value: 'private', label: 'Private' },
            ]}
            onChange={(v) => change(edit(draft, saved, 'visibility', v as 'public' | 'private'))}
          />
        ) : (
          <Fixed label="Visibility" value={visibility === 'public' ? 'Public' : 'Private'} />
        ))}
      {saved.key && <Fixed label="Key" value={saved.key} />}
    </div>
  )
}

const dot = (color: string) => <span class="pset-dot" style={{ background: color }} aria-hidden="true" />

// The category sets the light and the order. It stays in OverSire and does not change the tracker group.
function Workflow({ project, local, set, tracker, saved }: FormProps) {
  const shown = useProjectRead<{ id: string; category: string }[]>('project.statuses', project)
  const pick = async (o: TrackerStatus, category: string) => {
    if (await set(['categories', o.id], category || null)) await shown.reload()
  }
  return (
    <div class="fm">
      <p class="s m">
        The category of a status sets the light, the order and "Show done". It does not change {tracker}.
      </p>
      {saved.statuses.map((o) => {
        const mine = local.categories?.[o.id]
        const effective = shown.data.value?.find((s) => s.id === o.id)?.category
        const auto = !mine && CATEGORIES.find((c) => c.value === effective)?.label
        return (
          <SettingRow
            key={o.id}
            label={o.name}
            help={
              <>
                {dot(o.color)}
                {o.group && `${tracker} group: ${o.group}. `}
                {mine ? 'Changed.' : 'Auto.'}
              </>
            }
          >
            {(control) => (
              <select {...control} class="sel" onChange={(e) => void pick(o, e.currentTarget.value)}>
                <option value="" selected={!mine}>
                  {auto ? `Auto: ${auto}` : 'Auto'}
                </option>
                {CATEGORIES.map((c) => (
                  <option key={c.value} value={c.value} selected={c.value === mine}>
                    {c.label}
                  </option>
                ))}
              </select>
            )}
          </SettingRow>
        )
      })}
    </div>
  )
}

function Labels({ project, saved, settings }: FormProps & { settings: Resource<ProjectTrackerSettings> }) {
  const add = async (form: HTMLFormElement) => {
    const name = (form.elements.namedItem('label') as HTMLInputElement).value.trim()
    if (!name) return
    if (!(await run('project.addLabel', { project, name, color: labelColor(saved.labels.length) }))) return
    form.reset()
    await run('project.refresh', { project })
    await settings.reload()
  }
  return (
    <>
      <ul class="pset-list" aria-label="Labels">
        {saved.labels.map((l) => (
          <li key={l.id}>
            {dot(l.color)}
            {l.name}
          </li>
        ))}
        {!saved.labels.length && <li class="s m">No labels</li>}
      </ul>
      {saved.editable.includes('labels') && (
        <CanWrite>
          <form
            class="f pset-add"
            onSubmit={(e) => {
              e.preventDefault()
              void add(e.currentTarget)
            }}
          >
            <input name="label" type="text" class="inp" aria-label="Label name" placeholder="Label name" />
            <Button type="submit">New label</Button>
          </form>
        </CanWrite>
      )}
    </>
  )
}

function Members({ saved, tracker }: FormProps) {
  return (
    <>
      <p class="s m">{tracker} manages members and roles.</p>
      <ul class="pset-list" aria-label="Members">
        {saved.members.map((m) => (
          <li key={m.person.id} class="f pset-wrap">
            <span>{m.person.name}</span>
            <span class="s m n">{m.person.login && `@${m.person.login}`}</span>
            <span class="grow" />
            <span class="tag">{m.role ?? 'member'}</span>
          </li>
        ))}
      </ul>
    </>
  )
}

const word = (name: string) => name.charAt(0).toUpperCase() + name.slice(1)

function Features({ saved, draft, change, tracker }: FormProps) {
  return (
    <div class="fm">
      {Object.entries(saved.features).map(([name, on]) => {
        const can = saved.editable.includes('features') && !saved.readOnlyFeatures.includes(name)
        return (
          <SwitchRow
            key={name}
            label={word(name)}
            help={[
              name === 'intake' ? 'OverSire uses Intake for triage.' : '',
              can ? '' : `${tracker} does not let OverSire change it.`,
            ]
              .join(' ')
              .trim()}
            checked={draft.features?.[name] ?? on}
            disabled={!can}
            onChange={(next) => change(editFeature(draft, saved, name, next))}
          />
        )
      })}
    </div>
  )
}

const FORMS = { general: General, workflow: Workflow, labels: Labels, members: Members, features: Features }

export function Tracker(props: Props) {
  const { project, row, tracker, section, settings } = props
  const [draft, setDraft] = useState<Draft>({})
  const [busy, setBusy] = useState(false)
  const reload = async () => {
    await run('project.refresh', { project })
    await settings.reload()
  }
  const submit = async () => {
    setBusy(true)
    if (await run('project.updateSettings', { project, patch: draft })) {
      setDraft({})
      await settings.reload()
    }
    setBusy(false)
  }
  const Form = FORMS[section as keyof typeof FORMS]
  return (
    <>
      <Loaded of={settings}>
        {(saved) => <Form {...props} saved={saved} draft={draft} change={setDraft} />}
      </Loaded>
      {Object.keys(draft).length > 0 && (
        <div class="note pset-wrap" role="status">
          <span class="grow">
            This changes {draftFields(draft)} in {tracker} for everyone.
          </span>
          <Button kind="ghost" disabled={busy} onClick={() => setDraft({})}>
            Revert
          </Button>
          <Button kind="main" disabled={busy} onClick={() => void submit()}>
            Save to {tracker}
          </Button>
        </div>
      )}
      <div class="f pset-wrap">
        <EditInTracker row={row} tracker={tracker} />
        <span class="grow" />
        <CanWrite>
          <Button small onClick={() => void reload()}>
            Read from {tracker} again
          </Button>
        </CanWrite>
      </div>
    </>
  )
}

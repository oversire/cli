import { useState } from 'preact/hooks'
import { send } from '../../../api/client'
import { useLooks } from '../../../api/looks'
import { canWrite } from '../../../api/session'
import type { AgentAccountsPage } from '../../../api/wire/agent-account'
import type { ArtifactMoveResult, ArtifactsPage } from '../../../api/wire/artifact'
import { ask } from '../../../ui/ask'
import { Button } from '../../../ui/Button'
import { Checkbox } from '../../../ui/Checkbox'
import { Dialog } from '../../../ui/Dialog'
import { Field } from '../../../ui/Field'
import { Link } from '../../../ui/Link'
import { Loaded } from '../../../ui/Loaded'
import { ProjectMark } from '../../../ui/ProjectMark'
import { Section } from '../../../ui/Section'
import { Select } from '../../../ui/Select'
import { Tag } from '../../../ui/Tag'
import { TextInput } from '../../../ui/TextInput'
import { toast } from '../../../ui/toast'
import { act, runAction, useAction, useGet, write } from '../agents/api'
import { options } from '../agents/model'
import { FormError, Item, List, SwitchRow } from '../agents/parts'
import { SettingsBody, type Shown, useSettings } from '../frame/useSettings'
import { ChipSet } from './Chipset'
import { read } from './model'

type Workspace = {
  id: string
  builtin?: boolean // the ticket store of OverSire
  projects?: { key: string; name: string; tracked: boolean }[]
  error?: string
}
type Available = { workspaces: Workspace[] }

const nameOf = (w: Workspace) => (w.builtin ? 'OverSire' : w.id)

type Entry = {
  artifacts?: string
  github?: string[]
  muted?: boolean
  notifications?: unknown
  orcaRoot?: string
  planRunbook?: string
  runbook?: string
}

const entryOf = (book: Shown, key: string): Entry =>
  (read(book.value, 'settings') as Record<string, Entry> | undefined)?.[key.toUpperCase()] ?? {}

function detail(book: Shown, account: string, e: Entry): string {
  const books = (read(book.value, 'runtime.runbooks') ?? []) as { id: string; name: string }[]
  const runbook = (id: string) => books.find((r) => r.id === id)?.name ?? id
  const repos = e.github?.length ?? 0
  return [
    account,
    repos ? `${repos} ${repos === 1 ? 'repository' : 'repositories'}` : '',
    e.orcaRoot ? 'Orca root' : '',
    e.notifications ? 'own notifications' : '',
    `runbooks ${runbook(e.planRunbook || 'plan')}, ${runbook(e.runbook || 'ship')}`,
  ]
    .filter(Boolean)
    .join(' · ')
}

function Picker({ available, book, onClose }: PickerProps) {
  const [error, setError] = useState<string>()
  const allOf = (read(book.book.data.value?.value, 'allOf') ?? []) as string[]
  const run = async (id: string, args: object) =>
    setError(await write('', () => runAction(id, args), available, book.book))
  return (
    <Dialog title="Projects to track" onClose={onClose} width={520}>
      <FormError text={error} />
      <Loaded
        of={available}
        empty={(d) => (d.workspaces.length ? undefined : 'No tracker account yet. Add one in Vendors.')}
      >
        {(d) => (
          <div class="gen-picker">
            {d.workspaces.map((w) => {
              const all = allOf.includes(w.id)
              const projects = w.projects ?? []
              return (
                <fieldset key={w.id} class="gen-group" disabled={!canWrite.value}>
                  <legend>
                    {nameOf(w)}{' '}
                    <span class="s m">
                      {all ? `All ${projects.length}, with new projects` : `${projects.length} projects`}
                    </span>
                  </legend>
                  <div class="f">
                    <Button
                      small
                      onClick={() =>
                        void run(all ? 'project.untrack' : 'project.track', { account: w.id, all: true })
                      }
                    >
                      {all ? 'Untrack all' : 'Track all'}
                    </Button>
                    <Button small onClick={() => void run('project.catalogRefresh', { workspace: w.id })}>
                      Read again
                    </Button>
                  </div>
                  {w.error && <FormError text={w.error} />}
                  {all && <p class="s m">Untrack all to pick single projects.</p>}
                  {projects.map((p) => (
                    <Checkbox
                      key={p.key}
                      label={`${p.name} (${p.key})`}
                      checked={p.tracked}
                      disabled={all}
                      onChange={(on) =>
                        void run(on ? 'project.track' : 'project.untrack', { project: `${w.id}/${p.key}` })
                      }
                    />
                  ))}
                </fieldset>
              )
            })}
          </div>
        )}
      </Loaded>
      <div class="f end">
        <Button kind="main" onClick={onClose}>
          Done
        </Button>
      </div>
    </Dialog>
  )
}

type PickerProps = {
  available: ReturnType<typeof useAction<Available>>
  book: ReturnType<typeof useSettings>
  onClose(): void
}

function NewProject({ onMade, onClose }: { onMade(): Promise<unknown>; onClose(): void }) {
  const [name, setName] = useState('')
  const [key, setKey] = useState('')
  const [error, setError] = useState<string>()
  const [busy, setBusy] = useState(false)
  const make = async () => {
    if (busy) return
    setBusy(true)
    let done = ''
    const failed = await write('', async () => {
      done = await runAction('project.create', { key: key.trim(), name: name.trim() })
    })
    setBusy(false)
    setError(failed)
    if (failed) return
    toast({ title: done, state: 'pass' })
    onClose()
    await onMade()
  }
  return (
    <Dialog title="New project" onClose={onClose} width={460}>
      <form
        class="secret"
        onSubmit={(e) => {
          e.preventDefault()
          void make()
        }}
      >
        <p class="m">The tickets stay in OverSire, on your home machine.</p>
        <Field label="Name">
          <TextInput value={name} required onInput={(e) => setName(e.currentTarget.value)} />
        </Field>
        <Field
          label="Key"
          hint="2 to 12 letters and numbers. A ticket gets this key and a number, for example GARDEN-1."
        >
          <TextInput value={key} required maxLength={12} onInput={(e) => setKey(e.currentTarget.value)} />
        </Field>
        <FormError text={error} />
        <div class="f end">
          <Button kind="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" kind="main" disabled={!name.trim() || !key.trim()} aria-disabled={busy}>
            Make the project
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

function Tracked() {
  const book = useSettings('projects')
  const available = useAction<Available>('project.available')
  const accounts = useGet<AgentAccountsPage>('/v1/agent-accounts')
  const artifacts = useGet<ArtifactsPage>('/v1/artifacts?all=1')
  const looks = useLooks()
  const [picking, setPicking] = useState(false)
  const [making, setMaking] = useState(false)
  const claude = (accounts.data.value?.defined ?? [])
    .filter((a) => a.def.harness === 'claude')
    .map((a) => ({ value: a.def.id, label: `Claude · ${a.def.label ?? a.def.id}` }))
  const targets = [{ value: 'mac', label: 'This Mac' }, ...claude]

  const moveTo = async (project: string, to: string) => {
    if (!(await act('Saved', () => runAction('project.setArtifacts', { project, to }), book.book))) return
    const old = (artifacts.data.value?.artifacts ?? []).filter(
      (a) => a.project === project && (a.target || 'mac') !== to,
    ).length
    if (!old) return
    const label = targets.find((t) => t.value === to)?.label ?? to
    const title = `Move ${old} ${old === 1 ? 'artifact' : 'artifacts'} of ${project} to ${label} now?`
    if (!(await ask({ title, body: 'Else they stay where they are.', yes: 'Move' }))) return
    await act(
      '',
      async () => {
        const r = await send<ArtifactMoveResult>('POST', '/v1/artifacts/move', { to, project })
        toast({
          title: `Moved ${r.moved.length}, kept ${r.kept.length}`,
          state: r.kept.length ? 'warn' : 'pass',
        })
      },
      artifacts,
    )
  }

  return (
    <Section
      title="Tracked projects"
      end={
        <>
          <Button small onClick={() => setPicking(true)}>
            Add or remove projects
          </Button>
          {canWrite.value && (
            <Button small onClick={() => setMaking(true)}>
              New project
            </Button>
          )}
        </>
      }
    >
      <SettingsBody of={book.book} page="projects">
        {(shown) => (
          <Loaded
            of={available}
            empty={(d) =>
              d.workspaces.some((w) => w.projects?.some((p) => p.tracked))
                ? undefined
                : 'No project yet. Add one.'
            }
          >
            {(d) => (
              <List label="Tracked projects" cols="proj">
                <li class="row hdr" aria-hidden="true">
                  <span />
                  <span />
                  <span class="k">Key</span>
                  <span class="head s m">Artifacts go to</span>
                </li>
                {d.workspaces.flatMap((w) =>
                  (w.projects ?? [])
                    .filter((p) => p.tracked)
                    .map((p) => {
                      const key = p.key.toUpperCase()
                      const entry = entryOf(shown, key)
                      const look = looks.data.value?.[key]
                      const target = entry.artifacts || 'mac'
                      return (
                        <Item
                          key={`${w.id}/${p.key}`}
                          lead={
                            <ProjectMark
                              name={p.name}
                              hue={look?.color ?? 'var(--sky)'}
                              image={look?.image}
                            />
                          }
                          title={
                            <>
                              <b>{p.name}</b>
                              {entry.muted && <Tag>Muted</Tag>}
                            </>
                          }
                          k={p.key}
                          sub={detail(shown, nameOf(w), entry)}
                        >
                          <Link
                            class="btn sm"
                            to={`project/${key}/settings`}
                            aria-label={`Settings of ${p.name}`}
                          >
                            Settings
                          </Link>
                          <Select
                            aria-label={`Artifacts go to, ${p.name}`}
                            disabled={!canWrite.value}
                            value={target}
                            options={options(targets, target)}
                            onChange={(e) => void moveTo(key, e.currentTarget.value)}
                          />
                        </Item>
                      )
                    }),
                )}
              </List>
            )}
          </Loaded>
        )}
      </SettingsBody>
      {picking && <Picker available={available} book={book} onClose={() => setPicking(false)} />}
      {making && (
        <NewProject
          onClose={() => setMaking(false)}
          onMade={() => Promise.all([available.reload(), book.book.reload()])}
        />
      )}
    </Section>
  )
}

const LINK_RULES = [
  { value: 'card', label: 'Orca card is the key' },
  { value: 'folder', label: 'Worktree .wt/<key>' },
  { value: 'prefix', label: 'Branch starts with the key' },
  { value: 'pr', label: 'Pull request names the key' },
  { value: 'trailer', label: 'Commit title names the key' },
  { value: 'branch', label: 'Run branch is the checkout' },
  { value: 'head', label: 'Run commit is HEAD' },
]

const WRITES = [
  { value: 'links', label: 'Links' },
  { value: 'labels', label: 'Session labels' },
  { value: 'block', label: 'OverSire block' },
  { value: 'sessionComment', label: 'Session comment (AI)' },
  { value: 'moveToReview', label: 'Move to In review on a pull request' },
]

function Linking() {
  const linking = useSettings('linking')
  const agents = useSettings('agents')
  return (
    <>
      <Section title="Link an item to code when">
        <SettingsBody of={linking.book} page="projects">
          {({ value }) => (
            <ChipSet
              label="Link an item to code when"
              keys={LINK_RULES}
              on={(key) => !!read(value, key)}
              save={(key, on) => void linking.set({ [key]: on })}
            />
          )}
        </SettingsBody>
      </Section>
      <Section title="Write back">
        <SettingsBody of={agents.book} page="projects">
          {({ value }) => {
            const enabled = !!read(value, 'writeBack.enabled')
            return (
              <>
                <div class="fm">
                  <SwitchRow
                    label="Write back to the trackers"
                    help="Off keeps your trackers read only. OverSire never edits text that people wrote."
                    checked={enabled}
                    onChange={(on) => void agents.set({ 'writeBack.enabled': on })}
                  />
                </div>
                <ChipSet
                  label="What OverSire writes"
                  keys={WRITES}
                  disabled={!enabled}
                  on={(key) => !!read(value, `writeBack.${key}`)}
                  save={(key, on) => void agents.set({ [`writeBack.${key}`]: on })}
                />
                <p class="s m">
                  Links and labels go in one time. The OverSire block sits between markers at the end of the
                  body.
                </p>
              </>
            )
          }}
        </SettingsBody>
      </Section>
    </>
  )
}

export function Projects() {
  return (
    <>
      <Tracked />
      <Linking />
    </>
  )
}

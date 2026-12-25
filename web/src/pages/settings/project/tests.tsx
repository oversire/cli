// The section Tests: the test map of each repo of the project, then the settings of Verify.
import type { ComponentChildren } from 'preact'
import { useLayoutEffect, useRef, useState } from 'preact/hooks'
import { get, send } from '../../../api/client'
import { type Resource, useResource } from '../../../api/resource'
import { canWrite, session } from '../../../api/session'
import type { CIWorkflows } from '../../../api/wire/ci'
import type {
  TestMapHistory,
  TestMapRevision,
  TestMapSuite,
  TestMapsPage,
  TestMapView,
} from '../../../api/wire/test-map'
import type { VerifyMachines, VerifyRepoSettings } from '../../../api/wire/verify-run'
import { ask } from '../../../ui/ask'
import { Button } from '../../../ui/Button'
import { Checkbox } from '../../../ui/Checkbox'
import { Link } from '../../../ui/Link'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { Segmented } from '../../../ui/Segmented'
import { save } from './data'
import { CanWrite, type SectionProps, SelectRow } from './parts'
import {
  type DiffLine,
  type DraftSuite,
  diffSummary,
  fromDraft,
  linkedRepos,
  problem,
  suiteDiff,
  suiteTitle,
  targetText,
  toDraft,
  unitRows,
  withUnmapped,
} from './testmap'

type Path = `/v1/${string}`

const mapPath = (verb: string, repo: string, extra = ''): Path =>
  `/v1/test-maps${verb}?repo=${encodeURIComponent(repo)}${extra}`

const when = (at: string) => new Date(at).toLocaleString()

// An editor works on the suites of one revision. approve decides the proposal with the edited suites.
type Editing = { base: number; approve: boolean; draft: DraftSuite[] }

function useRepoMap(
  project: string,
  repo: string,
  view: TestMapView | undefined,
  reload: () => Promise<void>,
) {
  const [busy, setBusy] = useState('')
  const base = view?.revision ?? 0
  const write = async (what: string, done: string, call: () => Promise<unknown>) => {
    setBusy(what)
    const ok = await save(call, done)
    if (ok) await reload()
    setBusy('')
    return ok
  }
  return {
    busy,
    askAI: (mode: 'draft' | 'check') =>
      write('AI reads the repository', 'The AI draft is ready', () =>
        send('POST', mapPath('/ask', repo, `&mode=${mode}&project=${project}`)),
      ),
    refresh: () =>
      write('Reads the checkout', 'The map is new', () => send('POST', mapPath('/refresh', repo))),
    decide: (approve: boolean, suites?: TestMapSuite[], at = base) =>
      write('Saves', approve ? 'The map is approved' : 'The draft is rejected', () =>
        send('POST', mapPath('/decide', repo), { base: at, approve, suites, project }),
      ),
    put: (suites: TestMapSuite[], at = base) =>
      write('Saves', 'The map is saved', () =>
        send('PUT', mapPath('', repo), { base: at, state: view?.state ?? 'active', suites, project }),
      ),
    restore: async (revision: number) => {
      const yes = await ask({
        title: `Restore revision ${revision}`,
        body: `The map of ${repo} goes back to this revision.`,
        yes: 'Restore',
      })
      if (!yes) return
      await write('Saves', 'The map is restored', () =>
        send('POST', mapPath('/restore', repo), { base, revision, project }),
      )
    },
  }
}

type RepoModel = ReturnType<typeof useRepoMap>

function Diff({ lines }: { lines: DiffLine[] }) {
  return (
    <ul class="pset-diff" aria-label="Changes">
      {lines.map((l) => (
        <li key={l.sign + l.text} data-sign={l.sign}>
          <span aria-hidden="true">{l.sign} </span>
          <span class="sr">{l.sign === '+' ? 'Added' : 'Removed'} </span>
          {l.text}
        </li>
      ))}
    </ul>
  )
}

function Proposal({ view, model, onEdit }: { view: TestMapView; model: RepoModel; onEdit(): void }) {
  const [open, setOpen] = useState(false)
  const p = view.pending
  if (!p) return null
  const lines = suiteDiff(view.suites, p.suites)
  return (
    <div class="pset-proposal">
      <div class="note pset-wrap">
        <span class="grow">
          <strong>An AI draft waits.</strong> {diffSummary(lines)}. {when(p.at)}
          {p.engine && `, ${p.engine}`}
        </span>
        <Button small aria-expanded={open} onClick={() => setOpen(!open)}>
          Review
        </Button>
        <CanWrite>
          <Button small kind="main" disabled={!!model.busy} onClick={() => void model.decide(true)}>
            Approve
          </Button>
          <Button small onClick={onEdit}>
            Edit draft
          </Button>
          <Button small kind="risk" disabled={!!model.busy} onClick={() => void model.decide(false)}>
            Reject
          </Button>
        </CanWrite>
      </div>
      {open && (
        <>
          <Diff lines={lines} />
          {p.notes?.map((n) => (
            <p key={n} class="s m">
              {n}
            </p>
          ))}
        </>
      )}
    </div>
  )
}

function Suite({ suite, view }: { suite: TestMapSuite; view: TestMapView }) {
  const units = unitRows(suite, view)
  return (
    <>
      <h4>
        {suiteTitle(suite, view)} {suite.root !== '.' && <span class="s m">in {suite.root}</span>}
      </h4>
      {units.length > 0 && (
        <ul class="pset-units" aria-label={`Units of ${suite.id}`}>
          {units.map((u) => (
            <li key={u.name}>
              <span class="n">{u.name}</span>
              <span class="s n">{u.reads.join(', ')}</span>
              <span class="s m">
                {[u.deps === undefined ? '' : `${u.deps} deps`, u.args, u.source].filter(Boolean).join(' · ')}
              </span>
            </li>
          ))}
        </ul>
      )}
      {!!suite.rules?.length && (
        <ul class="pset-rules" aria-label={`Rules of ${suite.id}`}>
          {suite.rules.map((r) => (
            <li key={r.glob + targetText(r)}>
              <span class="n">{r.glob}</span> → {targetText(r)}
            </li>
          ))}
        </ul>
      )}
    </>
  )
}

function Unmapped({ view, model, onAssign }: { view: TestMapView; model: RepoModel; onAssign(): void }) {
  const u = view.unmapped
  if (!u?.files) return null
  return (
    <div class="note pset-wrap">
      <span class="grow">
        <strong>Unmapped:</strong> {u.files} files in {u.dirs.map((d) => `${d.dir}/`).join(', ')}. A change
        there runs all tests.
      </span>
      <CanWrite>
        <Button small disabled={!!model.busy} onClick={() => void model.put(withUnmapped(view, 'none'))}>
          Mark as no tests
        </Button>
        <Button small onClick={onAssign}>
          Assign to units
        </Button>
      </CanWrite>
    </div>
  )
}

function Suspects({ view, model }: { view: TestMapView; model: RepoModel }) {
  const n = view.suspects?.length
  if (!n) return null
  return (
    <div class="note pset-wrap">
      <span class="grow">
        <strong>
          {n} map {n === 1 ? 'error' : 'errors'} in 30 days:
        </strong>{' '}
        {view.suspects?.map((s) => `${s.suite} ${s.unit}`).join(', ')}
      </span>
      <CanWrite>
        <Button small disabled={!!model.busy} onClick={() => void model.askAI('check')}>
          Ask AI to check
        </Button>
      </CanWrite>
    </div>
  )
}

function History({ repo, view, model }: { repo: string; view: TestMapView; model: RepoModel }) {
  const history = useResource(
    `pset-history:${repo}`,
    (signal) => get<TestMapHistory>(`/v1/test-maps/history`, { query: { repo, limit: 20 }, signal }),
    ['kind/verify.map.changed', 'state/testmap'],
  )
  const line = (r: TestMapRevision) =>
    [r.action, r.actor, r.via, when(r.at), r.summary].filter(Boolean).join(' · ')
  return (
    <Loaded of={history}>
      {({ revisions }) => {
        const previous = revisions.find((r) => r.revision < view.revision)
        return (
          <div>
            <CanWrite>
              {previous && (
                <Button small onClick={() => void model.restore(previous.revision)}>
                  Undo last change
                </Button>
              )}
            </CanWrite>
            <ul class="pset-list" aria-label={`History of ${repo}`}>
              {revisions.map((r) => (
                <li key={r.revision} class="f pset-wrap">
                  <span class="n">{r.revision}</span>
                  <span class="grow">{line(r)}</span>
                  {r.revision === view.revision ? (
                    <span class="tag">Current</span>
                  ) : (
                    <CanWrite>
                      <Button small onClick={() => void model.restore(r.revision)}>
                        Restore
                      </Button>
                    </CanWrite>
                  )}
                </li>
              ))}
            </ul>
          </div>
        )
      }}
    </Loaded>
  )
}

type Row = Record<string, string>

// A list of rows with text fields. The names of the fields are the labels.
function Rows({
  what,
  rows,
  fields,
  change,
  add,
}: {
  what: string
  rows: Row[]
  fields: { key: string; label: string; options?: [string, string][] }[]
  change(rows: Row[]): void
  add: Row
}) {
  const set = (at: number, key: string, value: string) =>
    change(rows.map((r, i) => (i === at ? { ...r, [key]: value } : r)))
  return (
    <>
      {rows.map((row, at) => (
        // The rows have no id. Each field takes its value from the draft.
        <div key={at} class="pset-row">
          {fields.map((f) =>
            f.options ? (
              <select
                key={f.key}
                class="sel"
                aria-label={`${what} ${at + 1}, ${f.label}`}
                onChange={(e) => set(at, f.key, e.currentTarget.value)}
              >
                {f.options.map(([value, label]) => (
                  <option key={value} value={value} selected={row[f.key] === value}>
                    {label}
                  </option>
                ))}
              </select>
            ) : (
              <input
                key={f.key}
                type="text"
                class="inp"
                aria-label={`${what} ${at + 1}, ${f.label}`}
                placeholder={f.label}
                value={row[f.key] ?? ''}
                onInput={(e) => set(at, f.key, e.currentTarget.value)}
              />
            ),
          )}
          <Button
            small
            kind="ghost"
            aria-label={`Remove ${what} ${at + 1}`}
            onClick={() => change(rows.filter((_, i) => i !== at))}
          >
            Remove
          </Button>
        </div>
      ))}
      <div>
        <Button small icon="plus" onClick={() => change([...rows, add])}>
          Add {what}
        </Button>
      </div>
    </>
  )
}

const UNIT_FIELDS = [
  { key: 'name', label: 'Name' },
  { key: 'globs', label: 'Globs, with commas' },
  { key: 'args', label: 'Arguments, with spaces' },
]
const RULE_FIELDS = [
  { key: 'glob', label: 'Glob' },
  {
    key: 'target',
    label: 'Target',
    options: [
      ['all', 'All tests'],
      ['none', 'No tests'],
      ['units', 'Units'],
    ] as [string, string][],
  },
  { key: 'units', label: 'Units, with commas' },
]

type EditorProps = {
  repo: string
  editing: Editing
  change(draft: DraftSuite[]): void
  submit(suites: TestMapSuite[]): Promise<void>
  close(): void
  busy: boolean
}

function Editor({ repo, editing, change, submit, close, busy }: EditorProps) {
  const suites = fromDraft(editing.draft)
  const wrong = problem(suites)
  const set = (at: number, next: Partial<DraftSuite>) =>
    change(editing.draft.map((s, i) => (i === at ? { ...s, ...next } : s)))
  const form = useRef<HTMLFormElement>(null)
  useLayoutEffect(() => form.current?.querySelector<HTMLElement>('input, select, button')?.focus(), [])
  const apply = () => {
    if (!wrong && !busy) void submit(suites)
  }
  return (
    <form
      ref={form}
      class="pset-editor"
      aria-label={`Edit the map of ${repo}`}
      onSubmit={(e) => {
        e.preventDefault()
        apply()
      }}
      onKeyDown={(e) => {
        if (e.key === 's' && (e.metaKey || e.ctrlKey)) {
          e.preventDefault()
          apply()
        } else if (e.key === 'Escape') close()
      }}
    >
      {editing.draft.map((s, at) => (
        <fieldset key={s.id}>
          <legend>{s.id}</legend>
          {(s.kind === 'ai' || s.kind === 'manual') && (
            <Rows
              what="unit"
              rows={s.units}
              fields={UNIT_FIELDS}
              add={{ name: '', globs: '', args: '' }}
              change={(units) => set(at, { units: units as DraftSuite['units'] })}
            />
          )}
          <Rows
            what="rule"
            rows={s.rules as Row[]}
            fields={RULE_FIELDS}
            add={{ glob: '', target: 'all', units: '', source: 'user' }}
            change={(rules) => set(at, { rules: rules as DraftSuite['rules'] })}
          />
        </fieldset>
      ))}
      {wrong && (
        <p class="s f" role="alert">
          {wrong}
        </p>
      )}
      <div class="f end">
        <Button kind="ghost" onClick={close}>
          Cancel
        </Button>
        <Button kind="main" type="submit" disabled={!!wrong || busy}>
          {editing.approve ? 'Save and approve' : 'Save'}
        </Button>
      </div>
    </form>
  )
}

type RepoProps = { project: string; repo: string; view: TestMapView | undefined; reload(): Promise<void> }

function RepoMap({ project, repo, view, reload }: RepoProps) {
  const model = useRepoMap(project, repo, view, reload)
  const [editing, setEditing] = useState<Editing>()
  const [history, setHistory] = useState(false)
  const [opener, setOpener] = useState<HTMLElement | null>(null)
  const open = (suites: TestMapSuite[], approve = false) => {
    setOpener(document.activeElement as HTMLElement | null)
    setEditing({ base: view?.revision ?? 0, approve, draft: toDraft(suites) })
  }
  const close = () => {
    setEditing(undefined)
    // The button of a banner can go away with the change. The focus then goes to the card.
    requestAnimationFrame(() => {
      if (opener?.isConnected) opener.focus()
      else document.getElementById(`pset-repo-${repo}`)?.focus()
    })
  }
  const submit = async (suites: TestMapSuite[]) => {
    if (!editing) return
    const done = editing.approve
      ? await model.decide(true, suites, editing.base)
      : await model.put(suites, editing.base)
    if (done) close()
  }
  return (
    <div class="box pset-repo">
      <div class="f pset-wrap">
        <h3 id={`pset-repo-${repo}`} class="n" tabIndex={-1}>
          {repo}
        </h3>
        {view && <span class="tag">{view.state === 'active' ? 'Active' : 'Off'}</span>}
        <span class="grow" />
        <CanWrite>
          {view && (
            <Button small disabled={!!editing} onClick={() => open(view.suites)}>
              Edit
            </Button>
          )}
          <Button small disabled={!!model.busy} onClick={() => void model.askAI(view ? 'check' : 'draft')}>
            {view ? 'Ask AI to check' : 'Draft with AI'}
          </Button>
          <Button small disabled={!!model.busy} onClick={() => void model.refresh()}>
            Refresh
          </Button>
        </CanWrite>
        {view && (
          <Button small aria-expanded={history} onClick={() => setHistory(!history)}>
            History
          </Button>
        )}
      </div>
      <p class="s m" role="status">
        {model.busy}
      </p>
      {view ? (
        <RepoBody view={view} model={model} open={open} />
      ) : (
        <p class="s m">No test map yet. A change in this repo runs all tests.</p>
      )}
      {editing && (
        <Editor
          repo={repo}
          editing={editing}
          change={(draft) => setEditing({ ...editing, draft })}
          submit={submit}
          close={close}
          busy={!!model.busy}
        />
      )}
      {history && view && <History repo={repo} view={view} model={model} />}
    </div>
  )
}

function RepoBody({
  view,
  model,
  open,
}: {
  view: TestMapView
  model: RepoModel
  open(suites: TestMapSuite[], approve?: boolean): void
}) {
  return (
    <>
      <Proposal view={view} model={model} onEdit={() => open(view.pending?.suites ?? [], true)} />
      <Unmapped view={view} model={model} onAssign={() => open(withUnmapped(view, 'units'))} />
      <Suspects view={view} model={model} />
      {view.suites.map((s) => (
        <Suite key={s.id} suite={s} view={view} />
      ))}
    </>
  )
}

type Verify = {
  machines: string[]
  repos: { settings: VerifyRepoSettings; workflows: string[] }[]
}

const settingsOf = (repo: string, project: string, signal?: AbortSignal) =>
  get<VerifyRepoSettings>('/v1/verify/settings', {
    query: { repo, project },
    ...(signal && { signal }),
  })

async function readVerify(project: string, repos: string[], signal: AbortSignal): Promise<Verify> {
  const places = await get<VerifyMachines>('/v1/verify/machines', { signal })
  return {
    machines: places.machines.map((m) => m.machine),
    repos: await Promise.all(
      repos.map(async (repo) => {
        const settings = await settingsOf(repo, project, signal)
        // A repo with no access has no list of workflows.
        const page = await get<CIWorkflows>('/v1/ci/workflows', { query: { repo }, signal }).catch(
          () => undefined,
        )
        const names = [
          ...(page?.workflows ?? []).map((w) => w.name),
          ...settings.jobs.map((j) => j.workflow ?? j.job),
        ]
        return { settings, workflows: [...new Set(names)] }
      }),
    ),
  }
}

function VerifyCard({ project, repos }: { project: string; repos: string[] }) {
  const verify = useResource(
    `pset-verify:${project}:${repos.join(',')}`,
    (signal) => readVerify(project, repos, signal),
    ['state/store', 'state/feed'],
  )
  // Reads the settings again first: the route takes the whole object.
  const change = async (of: string[], next: (s: VerifyRepoSettings) => VerifyRepoSettings) => {
    await save(async () => {
      for (const repo of of) {
        const fresh = await settingsOf(repo, project)
        const path = `/v1/verify/settings?repo=${encodeURIComponent(repo)}&project=${project}` as const
        await send('PUT', path, next(fresh))
      }
    }, 'Saved')
    await verify.reload()
  }
  return (
    <Section title="Verify">
      <p class="s m">Where agents of {project} run tests, and what a local pass covers.</p>
      <Loaded of={verify}>
        {(v) => {
          const first = v.repos[0]?.settings
          const runOn = first?.runOn ?? ''
          const machines = runOn && !v.machines.includes(runOn) ? [...v.machines, runOn] : v.machines
          return (
            <div class="fm">
              <SelectRow
                label="Where to run"
                value={runOn}
                options={[
                  { value: '', label: 'Any machine with a free slot' },
                  ...machines.map((m) => ({ value: m, label: m })),
                ]}
                onChange={(m) =>
                  void change(repos, ({ runOn: _, ...s }) => ({ ...s, ...(m && { runOn: m }) }))
                }
              />
              <div class="fr">
                <div class="grow">
                  Before push
                  <p class="s m">What happens when a push has no local pass.</p>
                </div>
                <fieldset class="pset-plain" disabled={!canWrite.value}>
                  <Segmented
                    label="Before push"
                    value={first?.pushCheck ?? 'warn'}
                    options={[
                      { value: 'warn', label: 'Warn' },
                      { value: 'block', label: 'Block' },
                      { value: 'off', label: 'Off' },
                    ]}
                    onChange={(v) =>
                      void change(repos, (s) => ({ ...s, pushCheck: v as VerifyRepoSettings['pushCheck'] }))
                    }
                  />
                </fieldset>
              </div>
              <Jobs verify={v} change={change} />
            </div>
          )
        }}
      </Loaded>
    </Section>
  )
}

function Jobs({
  verify,
  change,
}: {
  verify: Verify
  change(repos: string[], next: (s: VerifyRepoSettings) => VerifyRepoSettings): Promise<void>
}) {
  const boxes: ComponentChildren[] = verify.repos.flatMap(({ settings, workflows }) =>
    workflows.map((w) => (
      <li key={`${settings.repo}:${w}`}>
        <Checkbox
          label={`${settings.repo} · ${w}`}
          disabled={!canWrite.value}
          checked={settings.jobs.some((j) => (j.workflow ?? j.job) === w)}
          onChange={(on: boolean) =>
            void change([settings.repo], (s) => {
              const jobs = s.jobs.filter((j) => (j.workflow ?? j.job) !== w)
              return { ...s, jobs: on ? [...jobs, { workflow: w, job: '*', commands: [] }] : jobs }
            })
          }
        />
      </li>
    )),
  )
  return (
    <div class="fr">
      <div class="grow">
        CI jobs that a local pass covers
        {boxes.length ? (
          <ul class="pset-list" aria-label="CI jobs">
            {boxes}
          </ul>
        ) : (
          <p class="s m">No CI workflows known yet.</p>
        )}
      </div>
    </div>
  )
}

function Maps({
  project,
  github,
  maps,
}: {
  project: string
  github: string[]
  maps: Resource<TestMapsPage>
}) {
  return (
    <Loaded of={maps}>
      {(page) => {
        const repos = linkedRepos(
          github,
          page.maps.map((m) => m.repo),
        )
        if (!repos.length) {
          return (
            <p class="empty">
              This project has no GitHub repo.{' '}
              <Link to={`project/${project.toLowerCase()}/settings/links`}>Open Links</Link>
            </p>
          )
        }
        return (
          <>
            <p class="s m">
              Each repo has a test map: a change runs only the tests that it needs.{' '}
              {session.value?.home && `${session.value.home} keeps the maps.`}
            </p>
            {repos.map((repo) => (
              <RepoMap
                key={repo}
                project={project}
                repo={repo}
                view={page.maps.find((m) => m.repo === repo)}
                reload={() => maps.reload()}
              />
            ))}
            <VerifyCard project={project} repos={repos} />
          </>
        )
      }}
    </Loaded>
  )
}

export function Tests({ project, local }: SectionProps) {
  const maps = useResource('pset-maps', (signal) => get<TestMapsPage>('/v1/test-maps', { signal }), [
    'kind/verify.map.changed',
    'state/testmap',
  ])
  return <Maps project={project} github={local.github ?? []} maps={maps} />
}

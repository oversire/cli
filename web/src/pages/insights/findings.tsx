import { useState } from 'preact/hooks'
import { errorText, get, send } from '../../api/client'
import { type Resource, resource } from '../../api/resource'
import { canWrite, session } from '../../api/session'
import type { ProjectLinks } from '../../api/wire/app-call'
import type { RunbookRun } from '../../api/wire/runbook'
import type { VerifyFinding, VerifyFindingPatch, VerifyFindingState } from '../../api/wire/verify-finding'
import type { ProjectList } from '../../api/wire/work'
import { type Command, type RouteProps, useKeys } from '../../shell/registry'
import { back, navigate, setQuery } from '../../shell/router'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { Dialog } from '../../ui/Dialog'
import { Facts } from '../../ui/Facts'
import { Field } from '../../ui/Field'
import { Link } from '../../ui/Link'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { copy } from '../../ui/LogView'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Segmented } from '../../ui/Segmented'
import { Select } from '../../ui/Select'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { int, localDay, plural } from './format'
import { act, Frame, findingCounts, keep, OrgMenu, range, readAction, useLive } from './frame'

const STATES: Record<VerifyFindingState, string> = {
  new: 'New',
  open: 'Open',
  inProgress: 'In progress',
  fixed: 'Fixed',
  ignored: 'Ignored',
}
// The filter "Open" is each state that still needs work.
const ACTIVE: VerifyFindingState[] = ['new', 'open', 'inProgress']
const FILTERS = ['active', 'new', 'inProgress', 'fixed', 'ignored'] as const
type Filter = (typeof FILTERS)[number]

const SEVERITY = { high: 'High', medium: 'Medium', low: 'Low' }
const RANK = { high: 0, medium: 1, low: 2 }

const filterOf = (query: URLSearchParams): Filter => FILTERS.find((f) => f === query.get('state')) ?? 'active'

// The path of the list or of one finding, with the filters of this page.
function to(query: URLSearchParams, id?: string): string {
  const path = keep(id ? `insights/findings/${id}` : 'insights/findings')
  const state = query.get('state')
  return state ? `${path}${path.includes('?') ? '&' : '?'}state=${state}` : path
}

// The findings with a rank of the AI come first, else the server order (severity, then cost) stays.
function ordered(list: VerifyFinding[]): VerifyFinding[] {
  const rank = (f: VerifyFinding) => f.rank || Number.MAX_SAFE_INTEGER
  const cost = (f: VerifyFinding) => f.minutes30d ?? 0
  return [...list].sort((a, b) =>
    list.some((f) => f.rank)
      ? rank(a) - rank(b) || cost(b) - cost(a)
      : RANK[a.severity] - RANK[b.severity] || cost(b) - cost(a) || a.id.localeCompare(b.id),
  )
}

const listOf = (org: string, filter: Filter) =>
  resource(
    `insights:findings:${filter}:${org}`,
    (signal) =>
      get<{ findings: VerifyFinding[]; next?: string }>('/v1/verify/findings', {
        query: {
          state: filter === 'active' ? ACTIVE.join(',') : filter,
          org: org || undefined,
          limit: 500,
        },
        signal,
      }),
    ['kind/verify.finding.*', 'state/findings'],
  )

export function Findings({ query }: RouteProps) {
  const { org } = range(query)
  const filter = filterOf(query)
  const list = useLive(listOf(org, filter))
  const counts = useLive(findingCounts(org)).data.value?.counts ?? {}
  const open = ACTIVE.reduce((n, s) => n + (counts[s] ?? 0), 0)
  const title = list.data.value
    ? open
      ? `${plural(open, 'finding')} to fix.`
      : 'No CI waste found.'
    : 'Findings'
  // A click on a new finding sets it to open. A URL alone does not write.
  const opened = (e: MouseEvent) => {
    const id = (e.target as HTMLElement).closest('.lk')?.getAttribute('data-fid')
    const f = list.data.peek()?.findings.find((x) => x.id === id)
    if (f?.state === 'new' && canWrite.peek()) void setState(f.id, { state: 'open' })
  }
  return (
    <Frame
      title={title}
      answer="The detectors read the CI history. Up and Down move, Enter opens, Esc goes back."
      actions={<OrgMenu org={org} />}
      tools={
        <Segmented
          label="State"
          value={filter}
          options={FILTERS.map((f) => {
            const n = f === 'active' ? open : (counts[f] ?? 0)
            return { value: f, label: `${f === 'active' ? 'Open' : STATES[f]} · ${n}` }
          })}
          onChange={(v) => setQuery({ state: v === 'active' ? undefined : v })}
        />
      }
    >
      <Loaded of={list}>
        {(page) =>
          page.findings.length ? (
            // biome-ignore lint/a11y/noStaticElementInteractions: it sees the click of the links of the rows
            // biome-ignore lint/a11y/useKeyWithClickEvents: Enter on a link gives a click
            <div onClick={opened}>
              <Rows label="Findings">
                {ordered(page.findings).map((f) => (
                  <Row
                    key={f.id}
                    id={f.id}
                    to={to(query, f.id)}
                    title={f.title}
                    sub={[
                      SEVERITY[f.severity],
                      f.repo,
                      f.minutes30d ? `${int(f.minutes30d)} min, est.` : f.evidence.note,
                    ]
                      .filter(Boolean)
                      .join(' · ')}
                    end={<span class="s m">{STATES[f.state]}</span>}
                  />
                ))}
              </Rows>
              {page.next && <p class="s m">The list shows the first 500 findings.</p>}
            </div>
          ) : (
            <p class="empty">{filter === 'active' ? 'No CI waste found.' : 'No finding has this state.'}</p>
          )
        }
      </Loaded>
    </Frame>
  )
}

async function setState(id: string, patch: VerifyFindingPatch): Promise<boolean> {
  try {
    await send('POST', `/v1/verify/findings/${id}/state`, patch)
    return true
  } catch (e) {
    toast({ title: 'Could not change the finding', body: errorText(e), state: 'fail' })
    return false
  }
}

const findingOf = (id: string): Resource<VerifyFinding> =>
  resource(
    `insights:finding:${id}`,
    (signal) => get<VerifyFinding>(`/v1/verify/findings/${encodeURIComponent(id)}`, { signal }),
    ['kind/verify.finding.*', 'state/findings'],
  )

export function Finding({ params, query }: RouteProps) {
  const id = params.id ?? ''
  const finding = useLive(findingOf(id))
  const list = to(query)
  const [commands] = useState<Command[]>(() => [
    {
      id: 'insights.findings.back',
      title: 'Back to the findings',
      keys: 'Escape',
      run: () => ((history.state as { depth?: number } | null)?.depth ? back() : navigate(list)),
    },
  ])
  useKeys(commands)
  const f = finding.data.value
  return (
    <Frame
      title={f ? f.title : 'Finding'}
      answer={f && `${SEVERITY[f.severity]} · ${STATES[f.state]}`}
      crumb={[{ to: list, label: 'Findings' }]}
    >
      <Loaded of={finding}>{(f) => <Detail f={f} reload={() => finding.reload()} />}</Loaded>
    </Frame>
  )
}

// "noTimeout" → "No timeout".
function detectorName(id: string): string {
  const words = id.replace(/([A-Z])/g, ' $1').toLowerCase()
  return words.charAt(0).toUpperCase() + words.slice(1)
}

const lineClass = (line: string, n: number) =>
  /^(\+\+\+|---|@@)/.test(line) || (n === 0 && !/^[+-]/.test(line))
    ? 'm'
    : line.startsWith('+')
      ? 'add'
      : line.startsWith('-')
        ? 'del'
        : ''

function Evidence({ of }: { of: VerifyFinding['evidence'] }) {
  return (
    <Section title="Evidence">
      {of.runs?.length ? (
        <ul class="list">
          {of.runs.slice(0, 8).map((r) => (
            <li key={r.url}>
              <a href={r.url} target="_blank" rel="noreferrer">
                {r.number ? `run #${r.number}` : 'run'}
              </a>
              {r.minutes ? ` · ${int(r.minutes)} min` : ''}
              {r.at ? ` · ${localDay(r.at)}` : ''}
            </li>
          ))}
        </ul>
      ) : (
        <p>{of.note ?? `${int(of.count)} ${of.count === 1 ? 'match' : 'matches'}`}</p>
      )}
    </Section>
  )
}

function Detail({ f, reload }: { f: VerifyFinding; reload(): Promise<void> }) {
  const subject = f.subject || f.workflow
  const inEvidence = f.evidence.minutes
  return (
    <>
      <Actions f={f} reload={reload} />
      <Facts
        items={[
          { term: 'Repository', value: subject ? `${f.repo} · ${subject}` : f.repo },
          { term: 'Detector', value: f.rule ?? detectorName(f.detector) },
          {
            term: 'Cost',
            value: f.minutes30d
              ? `${int(f.minutes30d)} min in 30 days, est.${
                  inEvidence && inEvidence !== f.minutes30d ? ` · ${int(inEvidence)} min in the evidence` : ''
                }`
              : '—',
          },
          {
            term: 'Since',
            value: `${localDay(f.openedAt)}${f.lastSeen ? ` · last seen ${localDay(f.lastSeen)}` : ''}`,
          },
          ...(f.state === 'ignored' && f.reason ? [{ term: 'Reason', value: f.reason }] : []),
        ]}
      />
      <Evidence of={f.evidence} />
      {f.why && <p>Why, from the AI: {f.why}</p>}
      {f.diff && (
        <Section title="Proposed change, not checked">
          <pre class="diff">
            {f.diff
              .replace(/\n$/, '')
              .split('\n')
              .map((line, n) => (
                <span key={n} class={lineClass(line, n)}>
                  {line}
                  {'\n'}
                </span>
              ))}
          </pre>
        </Section>
      )}
      {f.steps?.length ? (
        <Section title="Steps">
          <ol class="list">
            {f.steps.map((s) => (
              <li key={s}>{s}</li>
            ))}
          </ol>
        </Section>
      ) : null}
    </>
  )
}

// The projects whose GitHub links cover the repository, and all projects.
async function projectsOf(repo: string): Promise<{ linked: string[]; all: string[] }> {
  const all = (await readAction<ProjectList>('project.list')).projects.map((p) => p.identifier).sort()
  const owner = repo.split('/')[0] ?? ''
  const want = [repo, owner].map((x) => x.toLowerCase())
  const links = await Promise.all(
    all.map((project) => readAction<ProjectLinks>('project.links', { project }).catch(() => undefined)),
  )
  const linked = all.filter((_, n) => links[n]?.github.some((g) => want.includes(g.toLowerCase())))
  return { linked, all }
}

type Plan = {
  mode: 'session' | 'item'
  projects: string[] // one is the linked project, more are a choice
  runbook?: string
  machine?: string
}

async function plan(f: VerifyFinding, mode: Plan['mode']): Promise<Plan> {
  const { linked, all } = await projectsOf(f.repo)
  const projects = linked.length === 1 ? linked : [...linked, ...all.filter((p) => !linked.includes(p))]
  if (mode === 'item') return { mode, projects }
  const [books, settings] = await Promise.all([
    readAction<{ id: string; name: string; steps: string[] }[]>('runbook.list'),
    readAction<{ sections: { sessions: { value: { sessions?: string } } } }>('settings.show', {
      section: 'sessions',
    }),
  ])
  const fix = books.find((b) => b.id === 'fix')
  if (!fix) throw new Error('There is no Fix runbook. Add it again in the runbook settings.')
  return {
    mode,
    projects,
    runbook: `${fix.name}, ${plural(fix.steps.length, 'step')}`,
    machine: settings.sections.sessions.value.sessions || session.peek()?.machine || 'the home machine',
  }
}

function useRun(id: string | undefined): RunbookRun | undefined {
  const run = id
    ? resource(
        `insights:run:${id}`,
        (signal) => get<RunbookRun>(`/v1/runbook-runs/${encodeURIComponent(id)}`, { signal }),
        ['state/runs'],
      )
    : undefined
  return useLive(run ?? NO_RUN).data.value
}

const NO_RUN = resource('insights:run:', () => Promise.resolve(undefined as unknown as RunbookRun), [])

// "OVERSIRE-412 · Fix runbook · step 2 of 4".
function progress(key: string, run: RunbookRun | undefined): string {
  if (!run || run.item.key !== key) return key
  const n = run.runbook.steps.findIndex((s) => s.id === run.current)
  const where = n >= 0 ? ` · step ${n + 1} of ${run.runbook.steps.length}` : ` · ${run.state}`
  return `${key} · ${run.runbook.name} runbook${where}`
}

function Actions({ f, reload }: { f: VerifyFinding; reload(): Promise<void> }) {
  const [asked, ask] = useState<Plan>()
  const [ignoring, ignore] = useState(false)
  const [busy, setBusy] = useState(false)
  const run = useRun(f.state === 'inProgress' ? f.run : undefined)
  const write = canWrite.value

  const fix = async (mode: Plan['mode'], project: string) => {
    setBusy(true)
    try {
      const r = await act('finding.fix', { id: f.id, mode, project })
      announce(r.summary)
      toast({ title: r.summary, state: 'pass' })
    } catch (e) {
      toast({ title: 'Could not make the item', body: errorText(e), state: 'fail' })
    }
    await reload()
    setBusy(false)
  }
  const start = async (mode: Plan['mode']) => {
    if (busy) return
    setBusy(true)
    try {
      const p = await plan(f, mode)
      const only = p.projects.length === 1 ? p.projects[0] : undefined
      if (!p.projects.length) throw new Error(`No project links ${f.repo}.`)
      if (mode === 'item' && only) return await fix(mode, only)
      ask(p)
    } catch (e) {
      toast({ title: 'Could not make the item', body: errorText(e), state: 'fail' })
    }
    setBusy(false)
  }
  const testMap = async () => {
    const { linked } = await projectsOf(f.repo)
    if (linked[0]) navigate(`project/${linked[0]}/settings/tests`)
    else toast({ title: `No project links ${f.repo}.`, state: 'warn' })
  }
  const copyPrompt = async () => {
    try {
      await copy(f.prompt ?? '')
      announce('The prompt is copied.')
      toast({ title: 'The prompt is copied', state: 'pass' })
    } catch (e) {
      toast({ title: 'Could not copy', body: errorText(e), state: 'fail' })
    }
  }

  const fixing = f.state === 'inProgress'
  // A fixed or an ignored finding has nothing to fix.
  const open = f.state === 'new' || f.state === 'open'
  return (
    <div class="f wrap">
      {fixing && f.item && <Link to={`item/${f.item}`}>{progress(f.item, run)}</Link>}
      {fixing && f.pr && (
        <a class="btn" href={f.pr} target="_blank" rel="noreferrer">
          Open pull request
        </a>
      )}
      {fixing && f.item && (
        <LinkButton to={`item/${f.item}`} kind="main">
          Open item
        </LinkButton>
      )}
      {open && f.fix === 'mapChange' && (
        <Button kind="main" onClick={() => void testMap()}>
          Open the test map
        </Button>
      )}
      {/* Not `disabled`: it drops the focus, and the dialog gives the focus back to the button. */}
      {open && f.fix !== 'mapChange' && write && (
        <Button kind="main" aria-disabled={busy} onClick={() => void start('session')}>
          Fix in a session
        </Button>
      )}
      {open && write && (
        <Button aria-disabled={busy} onClick={() => void start('item')}>
          Make item only
        </Button>
      )}
      {!fixing && (
        <Button icon="copy" disabled={!f.prompt} onClick={() => void copyPrompt()}>
          Copy prompt
        </Button>
      )}
      {open && write && <Button onClick={() => ignore(true)}>Ignore…</Button>}
      {asked && (
        <FixDialog
          f={f}
          plan={asked}
          onClose={() => ask(undefined)}
          onStart={(project) => {
            ask(undefined)
            void fix(asked.mode, project)
          }}
        />
      )}
      {ignoring && (
        <IgnoreDialog
          title={f.title}
          onClose={() => ignore(false)}
          onIgnore={async (reason, days) => {
            ignore(false)
            const until = days ? new Date(Date.now() + days * 86_400_000).toISOString() : undefined
            const ok = await setState(f.id, { state: 'ignored', reason, ...(until ? { until } : {}) })
            if (ok) announce('The finding is ignored.')
            await reload()
          }}
        />
      )}
    </div>
  )
}

type FixProps = { f: VerifyFinding; plan: Plan; onClose(): void; onStart(project: string): void }

function FixDialog({ f, plan, onClose, onStart }: FixProps) {
  const [project, setProject] = useState(plan.projects[0] ?? '')
  const session = plan.mode === 'session'
  return (
    <Dialog title={session ? 'Fix in a session?' : 'Which project gets the item?'} onClose={onClose}>
      {plan.projects.length > 1 ? (
        <Field label="Project" hint={`Choose the project of ${f.repo}.`}>
          <Select
            value={project}
            options={plan.projects.map((p) => ({ value: p, label: p }))}
            onChange={(e) => setProject(e.currentTarget.value)}
          />
        </Field>
      ) : (
        <p>Project: {project}</p>
      )}
      {session && (
        <>
          <p>Runbook: {plan.runbook}</p>
          <p>Machine: {plan.machine}</p>
        </>
      )}
      <p class="m">
        New item: Fix CI waste: {f.title} ({f.repo})
      </p>
      <div class="f end">
        <Button kind="ghost" onClick={onClose}>
          Cancel
        </Button>
        <Button kind="main" onClick={() => onStart(project)}>
          {session ? 'Start' : 'Make item'}
        </Button>
      </div>
    </Dialog>
  )
}

type IgnoreProps = { title: string; onClose(): void; onIgnore(reason: string, days: number): void }

function IgnoreDialog({ title, onClose, onIgnore }: IgnoreProps) {
  const [reason, setReason] = useState('')
  const [days, setDays] = useState('30')
  return (
    <Dialog title={`Ignore “${title}”?`} onClose={onClose}>
      <p class="m">The detector does not show this finding again for the time that you choose.</p>
      <form
        class="stack"
        onSubmit={(e) => {
          e.preventDefault()
          if (reason.trim()) onIgnore(reason.trim(), Number(days))
        }}
      >
        <Field label="Reason">
          <TextInput
            value={reason}
            placeholder="Why? For example: the release must run long."
            onInput={(e) => setReason(e.currentTarget.value)}
          />
        </Field>
        <Field label="Time">
          <Select
            value={days}
            options={[
              { value: '30', label: 'For 30 days' },
              { value: '0', label: 'Always' },
            ]}
            onChange={(e) => setDays(e.currentTarget.value)}
          />
        </Field>
        <div class="f end">
          <Button kind="ghost" type="button" onClick={onClose}>
            Cancel
          </Button>
          <Button kind="main" type="submit" disabled={!reason.trim()}>
            Ignore
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

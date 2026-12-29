import type { Resource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { RouteProps } from '../../shell/registry'
import { navigate, setQuery } from '../../shell/router'
import { Button } from '../../ui/Button'
import { Chips } from '../../ui/Chips'
import { IconButton } from '../../ui/IconButton'
import { Link } from '../../ui/Link'
import { Menu } from '../../ui/Menu'
import { NavTabs } from '../../ui/NavTabs'
import { PageHead } from '../../ui/PageHead'
import { Pane } from '../../ui/Pane'
import { Row, Rows } from '../../ui/Rows'
import { Status } from '../../ui/Status'
import { Switch } from '../../ui/Switch'
import { duration } from '../../ui/stripLayout'
import { runMenu } from './actions'
import { useRuns } from './data'
import { fixCI, fixVerify, RunDialogs, showNewVerify, showWorkflow } from './dialogs'
import { filterRuns, orgs, plural, type RunItem, repoName, type Tab } from './model'

export function RunsTabs() {
  return (
    <NavTabs
      label="Runs"
      tabs={[
        { to: 'runs', label: 'Live' },
        { to: 'runs/all', label: 'All' },
        { to: 'runs/failed', label: 'Failed' },
        { to: 'runs/linked', label: 'Linked' },
        { to: 'runs/unlinked', label: 'Unlinked' },
      ]}
    />
  )
}

export function RunsActions() {
  if (!canWrite.value) return null
  return (
    <>
      <Button icon="runs" onClick={() => showNewVerify()}>
        Run a Verify
      </Button>
      <Menu
        trigger={<IconButton icon="more" label="More actions" />}
        items={[
          { label: 'Run a workflow…', icon: 'runs', run: () => showWorkflow() },
          { label: 'Start a conductor run…', icon: 'runs', run: () => navigate('run/conduct/new') },
        ]}
      />
    </>
  )
}

// The problems of the two lists. The rows of before stay.
export function Problems({
  ci,
  verify,
}: {
  ci: Resource<{ degraded: boolean; stale: boolean; asOf: string }>
  verify: Resource<unknown>
}) {
  const page = ci.data.value
  const old = page && (page.degraded || page.stale)
  return (
    <>
      {[['GitHub', ci] as const, ['Verify', verify] as const].map(([name, r]) =>
        r.error.value ? (
          <div key={name} class="note" role="alert">
            <Status state="warn">{name}</Status>
            <span class="grow">{r.error.value.message}</span>
            <Button small onClick={() => void r.reload()}>
              Retry
            </Button>
          </div>
        ) : null,
      )}
      {old && (
        <div class="note">
          <Status state="warn">GitHub</Status>
          <span class="grow">
            OverSire cannot get new data from GitHub. The data is from {new Date(page.asOf).toLocaleString()}.
          </span>
        </div>
      )}
    </>
  )
}

function when(at: number): string {
  return new Date(at).toLocaleString([], {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  })
}

export function RunRow({ run }: { run: RunItem }) {
  const where = run.ci ? run.ci.branch : run.verify.machine
  const sub = [run.mark.word, repoName(run.repo), where, when(run.at)].filter(Boolean).join(' · ')
  const fix = () => (run.ci ? void fixCI(run.ci) : fixVerify(run.verify))
  return (
    <Row
      id={run.id}
      to={run.to}
      title={run.title}
      state={run.mark.state}
      {...(run.item ? { k: run.item } : {})}
      sub={sub}
      showActions={run.failed}
      actions={
        <>
          {run.failed && canWrite.value && (
            <Button small onClick={fix}>
              Fix
            </Button>
          )}
          <Menu
            trigger={<IconButton small icon="more" label={`Actions for ${run.title}`} />}
            items={runMenu(run, canWrite.value)}
          />
        </>
      }
      end={run.ms === undefined ? null : <span class="s m run-time">{duration(run.ms)}</span>}
    />
  )
}

const TITLES: Record<Exclude<Tab, 'failed'>, string> = {
  all: 'All runs',
  linked: 'Runs with an item',
  unlinked: 'Runs with no item',
}

function answer(tab: Tab, latest: boolean, rows: RunItem[]) {
  if (tab === 'unlinked')
    return (
      <>
        OverSire found no key in the branch, the title or the commits.{' '}
        <Link to="settings">Linking settings</Link>
      </>
    )
  if (latest) return 'Each row is the newest run of its workflow or command.'
  const repos = new Set(rows.map((r) => repoName(r.repo))).size
  return `CI runs and Verify runs, newest first. ${plural(repos, 'repository', 'repositories')}.`
}

export function ListPage({ tab, query }: { tab: Tab } & Pick<RouteProps, 'query'>) {
  const { ci, verify, items } = useRuns()
  const chips = query.get('chips')?.split(',').filter(Boolean) ?? []
  const latest = query.has('latest') ? query.get('latest') === '1' : tab === 'failed'
  const rows = filterRuns(items, { tab, chips, latest })
  const loading = !ci.data.value && !verify.data.value && !ci.error.value && !verify.error.value
  const title =
    tab === 'failed' ? (loading ? 'Failed runs' : `${plural(rows.length, 'run')} failed`) : TITLES[tab]
  const pick = (next: string[]) => {
    const all = next.includes('all') && chips.length > 0
    const kept = all ? [] : next.filter((c) => c !== 'all')
    setQuery({ chips: kept.length ? kept.join(',') : undefined })
  }
  return (
    <div class="pg fix">
      <PageHead title={title} answer={answer(tab, latest, rows)} actions={<RunsActions />} />
      <RunsTabs />
      <div class="tools run-filters">
        <Chips
          label="Show"
          value={chips.length ? chips : ['all']}
          onChange={pick}
          options={[
            { value: 'all', label: 'All' },
            { value: 'verify', label: 'Verify' },
            { value: 'github', label: 'GitHub' },
            ...orgs(items).map((o) => ({ value: o, label: o })),
          ]}
        />
        <span class="grow" />
        <Switch
          label="Latest per workflow"
          checked={latest}
          onChange={(on) => setQuery({ latest: on ? '1' : '0' })}
        />
      </div>
      <Pane>
        <Problems ci={ci} verify={verify} />
        {loading && <p class="empty">Loading</p>}
        {!loading && rows.length === 0 && <p class="empty">No run for this filter.</p>}
        {rows.length > 0 && (
          <Rows label={title}>
            {rows.map((r) => (
              <RunRow key={r.id} run={r} />
            ))}
          </Rows>
        )}
      </Pane>
      <RunDialogs />
    </div>
  )
}

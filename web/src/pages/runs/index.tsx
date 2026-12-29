import './runs.css'
import { get } from '../../api/client'
import type { CIRunsPage } from '../../api/wire/ci'
import type { VerifyRunsPage } from '../../api/wire/verify-run'
import type { PageArea, RouteProps } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { CIPage } from './ci'
import { failingBadge, runsBadge } from './data'
import { ListPage } from './list'
import { LivePage } from './live'
import { joinRuns, repoName, tabOf } from './model'
import { VerifyPage } from './verify'

function Runs({ params, query }: RouteProps) {
  const tab = tabOf(params.filter)
  return tab === 'live' ? <LivePage query={query} /> : <ListPage tab={tab} query={query} />
}

const Failing = ({ query }: RouteProps) => <ListPage tab="failed" query={query} />
const Unlinked = ({ query }: RouteProps) => <ListPage tab="unlinked" query={query} />

export const area: PageArea = {
  routes: [
    { path: 'runs/running', redirect: 'runs' },
    { path: 'runs/failed', view: Failing, nav: 'runs-failing' },
    { path: 'runs/unlinked', view: Unlinked, nav: 'runs-unlinked' },
    { path: 'runs/:filter?', view: Runs, nav: 'runs' },
    { path: 'run/verify/:id', view: VerifyPage, nav: 'runs' },
    { path: 'run/:org/:repo/:id', view: CIPage, nav: 'runs' },
  ],
  nav: [
    { id: 'runs', to: 'runs', label: 'Runs', icon: 'runs', section: 'main', order: 40, badge: runsBadge },
    {
      id: 'runs-failing',
      to: 'runs/failed',
      label: 'Failing runs',
      icon: 'failed',
      section: 'views',
      order: 20,
      badge: failingBadge,
    },
    {
      id: 'runs-unlinked',
      to: 'runs/unlinked',
      label: 'Unlinked runs',
      icon: 'unlinked',
      section: 'views',
      order: 30,
    },
  ],
  commands: [
    { id: 'runs.go', title: 'Go to Runs', icon: 'runs', keys: 'g r', run: () => navigate('runs') },
    { id: 'runs.verify', title: 'Run a Verify', icon: 'runs', run: () => navigate('runs?new=') },
  ],
  sources: [
    {
      group: 'Runs',
      items: async (signal) => {
        const [ci, verify] = await Promise.all([
          get<CIRunsPage>('/v1/ci/runs', { query: { limit: 100 }, signal }).catch(() => undefined),
          get<VerifyRunsPage>('/v1/verify/runs', { query: { limit: 100 }, signal }),
        ])
        return joinRuns(ci?.runs ?? [], verify.runs).map((r) => ({
          id: r.id,
          title: `${r.title} · ${repoName(r.repo)} · ${r.mark.word}`,
          ...(r.item ? { key: r.item } : {}),
          icon: 'runs' as const,
          to: r.to,
        }))
      },
    },
  ],
}

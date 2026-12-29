import './pulls.css'
import type { PageArea } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { readPulls, reviewBadge } from './data'
import { ListPage } from './list'
import { pullPath, STATES } from './model'
import { PullPage } from './page'

export const area: PageArea = {
  routes: [
    { path: 'prs', view: ListPage, nav: 'prs' },
    { path: 'pr/:org/:repo/:number', view: PullPage, nav: 'prs' },
  ],
  nav: [
    {
      id: 'prs',
      to: 'prs',
      label: 'Pull requests',
      icon: 'pr',
      section: 'main',
      order: 60,
      badge: reviewBadge,
    },
  ],
  commands: [
    { id: 'prs.go', title: 'Go to Pull requests', icon: 'pr', keys: 'g p', run: () => navigate('prs') },
  ],
  sources: [
    {
      group: 'Pull requests',
      // The open ones first. One read for each state: the daemon gives at most 200 rows.
      items: async (signal) =>
        (await Promise.all(STATES.map((state) => readPulls(signal, state)))).flat().map((pr) => ({
          id: `${pr.repo}#${pr.number}`,
          title: `${pr.title} · ${pr.repo}#${pr.number}`,
          ...(pr.item ? { key: pr.item } : {}),
          icon: 'pr' as const,
          state: pr.state.charAt(0) + pr.state.slice(1).toLowerCase(),
          to: pullPath(pr),
        })),
    },
  ],
}

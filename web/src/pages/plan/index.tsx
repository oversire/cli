// The plan and queue pages: a tab of the Work page and three tabs of a project.
import type { PageArea } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { PlanMap } from './Map'
import { ProjectQueue } from './ProjectQueue'
import { Queues } from './Queues'
import { Timeline } from './Timeline'

export const area: PageArea = {
  routes: [
    { path: 'queue', redirect: 'work/lanes' },
    { path: 'plan', redirect: 'work/lanes' },
  ],
  tabs: [
    { slot: 'work', id: 'lanes', label: 'Queues', order: 20, view: Queues },
    { slot: 'project', id: 'map', label: 'Map', order: 20, view: PlanMap, ownPane: true },
    { slot: 'project', id: 'timeline', label: 'Timeline', order: 30, view: Timeline, ownPane: true },
    { slot: 'project', id: 'queue', label: 'Queue', order: 40, view: ProjectQueue },
  ],
  commands: [{ id: 'queue.go', title: 'Go to the queues', run: () => navigate('work/lanes') }],
}

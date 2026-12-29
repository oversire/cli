// The plan and queue pages: a tab of the Work page, three tabs of a project and a tab of an epic.
import type { PageArea } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { EpicMap, PlanMap } from './Map'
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
    { slot: 'epic', id: 'map', label: 'Map', order: 35, view: EpicMap, ownPane: true },
    { slot: 'project', id: 'map', label: 'Map', order: 50, view: PlanMap, ownPane: true },
    { slot: 'project', id: 'timeline', label: 'Timeline', order: 60, view: Timeline, ownPane: true },
    { slot: 'project', id: 'queue', label: 'Queue', order: 70, view: ProjectQueue },
  ],
  commands: [{ id: 'queue.go', title: 'Go to the queues', run: () => navigate('work/lanes') }],
}

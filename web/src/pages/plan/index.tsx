// The plan and queue pages: tabs of a project.
import type { PageArea } from '../../shell/registry'
import { PlanMap } from './Map'
import { Timeline } from './Timeline'

export const area: PageArea = {
  tabs: [
    { slot: 'project', id: 'map', label: 'Map', order: 20, view: PlanMap },
    { slot: 'project', id: 'timeline', label: 'Timeline', order: 30, view: Timeline },
  ],
}

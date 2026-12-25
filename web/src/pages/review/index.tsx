import type { PageArea } from '../../shell/registry'
import { ChangesTab } from './desk'
import { ReviewTab } from './list'
import { PlanDesk } from './plan'

export const area: PageArea = {
  routes: [{ path: 'work/review/:key', view: PlanDesk, nav: 'work' }],
  tabs: [
    { slot: 'work', id: 'review', label: 'Review', order: 20, view: ReviewTab },
    { slot: 'item', id: 'changes', label: 'Changes', order: 20, view: ChangesTab },
  ],
}

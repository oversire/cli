import type { PageArea } from '../../shell/registry'
import { ChangesTab } from './desk'
import { ReviewTab } from './list'

export const area: PageArea = {
  tabs: [
    { slot: 'work', id: 'review', label: 'Review', order: 20, view: ReviewTab },
    { slot: 'item', id: 'changes', label: 'Changes', order: 20, view: ChangesTab },
  ],
}

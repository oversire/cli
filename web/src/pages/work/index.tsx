import type { PageArea } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { findTickets } from './data'
import { EpicsTab } from './Epics'
import { ItemsTab } from './Items'
import { Work } from './Work'

export const area: PageArea = {
  routes: [
    { path: 'work', redirect: 'work/items' },
    { path: 'mine', redirect: 'work/items' },
    { path: 'work/:tab?', view: Work, nav: 'work' },
  ],
  tabs: [
    { slot: 'work', id: 'items', label: 'Items', order: 10, view: ItemsTab, ownPane: true },
    { slot: 'work', id: 'epics', label: 'Epics', order: 15, view: EpicsTab, ownPane: true },
  ],
  nav: [{ id: 'work', to: 'work', label: 'Work', icon: 'work', section: 'main', order: 20 }],
  commands: [{ id: 'work.go', title: 'Go to Work', icon: 'work', keys: 'g w', run: () => navigate('work') }],
  sources: [{ group: 'Tickets', find: findTickets }],
}

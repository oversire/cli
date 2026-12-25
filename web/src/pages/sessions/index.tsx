import './sessions.css'
import type { PageArea } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { delayed } from './delayed'
import { ListPage } from './List'
import { NeedsPage } from './Needs'
import { ItemSessions, SessionPage } from './Session'

// Leaving the tab sends each answer that waits.
if (typeof document !== 'undefined') {
  document.addEventListener(
    'visibilitychange',
    () => document.visibilityState === 'hidden' && delayed.flush(),
  )
  addEventListener('pagehide', () => delayed.flush())
}

export const area: PageArea = {
  routes: [
    { path: 'sessions', view: ListPage, nav: 'sessions' },
    { path: 'agents', redirect: 'sessions' },
    { path: 'session/:id', view: SessionPage, nav: 'sessions' },
    { path: 'needs/:id', view: NeedsPage, nav: 'sessions' },
  ],
  tabs: [{ slot: 'item', id: 'session', label: 'Session', order: 40, view: ItemSessions }],
  nav: [{ id: 'sessions', to: 'sessions', label: 'Sessions', icon: 'term', section: 'main', order: 50 }],
  commands: [
    {
      id: 'sessions.go',
      title: 'Go to sessions',
      icon: 'term',
      keys: 'g s',
      run: () => navigate('sessions'),
    },
  ],
}

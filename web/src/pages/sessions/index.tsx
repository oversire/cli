import './sessions.css'
import type { PageArea } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { delayed } from './delayed'
import { ListPage } from './List'
import { NeedsPage } from './Needs'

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
    { path: 'needs/:id', view: NeedsPage, nav: 'sessions' },
  ],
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

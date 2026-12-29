import type { PageArea } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { NewSession } from './NewSession'
import { Worktrees } from './Worktrees'

export const area: PageArea = {
  routes: [{ path: 'sessions/new', view: NewSession, nav: 'sessions' }],
  tabs: [{ slot: 'work', id: 'worktrees', label: 'Worktrees', order: 40, view: Worktrees, ownPane: true }],
  commands: [
    { id: 'session.new', title: 'New session', icon: 'plus', keys: 'n', run: () => navigate('sessions/new') },
  ],
}

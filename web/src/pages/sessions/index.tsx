import './sessions.css'
import { get } from '../../api/client'
import type { DaemonSessionsPage, MachineSessions } from '../../api/wire/daemon'
import type { PageArea, PaletteItem } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { read } from './api'
import { delayed } from './delayed'
import { ListPage } from './List'
import { sessionPath } from './model'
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

// The rows of the session list, with the folder and the first prompt of the sessions of this daemon.
async function paletteSessions(signal: AbortSignal): Promise<PaletteItem[]> {
  const [list, own] = await Promise.all([
    read<MachineSessions>('session.list', {}, signal),
    get<DaemonSessionsPage>('/v1/sessions', { query: { schema: 3 }, signal }),
  ])
  const known = new Map(own.sessions.map((s) => [`${s.machine}:${s.id}`, s]))
  return list.sessions.map((row) => {
    const session = known.get(`${row.machine}:${row.id}`)
    const folder = session?.cwd.split(/[/\\]/).filter(Boolean).at(-1) ?? row.repo
    return {
      id: `${row.machine}:${row.id}`,
      title: [row.title || row.id, folder].filter(Boolean).join(' · '),
      // A key with a kind is not the key of a ticket.
      ...(row.key && !row.kind && { key: row.key }),
      icon: 'term',
      words: [session?.prompt, row.repo, row.branch].filter(Boolean).join(' '),
      to: sessionPath(row),
    }
  })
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
  sources: [{ group: 'Sessions', items: paletteSessions }],
}

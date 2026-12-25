import type { Parts } from '../frame/pages'
import { Stub } from '../frame/Stub'

export const general: Parts<'general' | 'projects' | 'repos' | 'vendors' | 'alerts' | 'logs'> = {
  general: {
    rows: ['Theme', 'Density', 'First page', 'Week starts on', 'Show finished items for'],
    view: Stub,
  },
  projects: { rows: [], view: Stub },
  repos: { rows: [], view: Stub },
  vendors: { rows: ['Address', 'Workspace', 'Token', 'Account'], view: Stub },
  alerts: {
    rows: ['An agent asks', 'A run fails', 'Work is ready to review', 'Quiet hours', 'Test'],
    view: Stub,
  },
  logs: { rows: [], view: Stub },
}

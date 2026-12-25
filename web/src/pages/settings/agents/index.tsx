import type { Parts } from '../frame/pages'
import { Stub } from '../frame/Stub'

export const agents: Parts<'agents' | 'accounts' | 'prices' | 'ai' | 'approvals'> = {
  agents: { rows: ['Model for workers', 'Tell the agent to go on'], view: Stub },
  accounts: { rows: ['Stop at'], view: Stub },
  prices: { rows: [], view: Stub },
  ai: { rows: ['Engine', 'API key', 'Limit each day'], view: Stub },
  approvals: { rows: [], view: Stub },
}

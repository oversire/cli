import type { Parts } from '../frame/pages'
import { Accounts } from './Accounts'
import { Agents } from './Agents'
import { AI } from './AI'
import { Approvals } from './Approvals'
import { Prices } from './Prices'
import './agents.css'

export const agents: Parts<'agents' | 'accounts' | 'prices' | 'ai' | 'approvals'> = {
  agents: {
    rows: [
      'Agent programs',
      'New agent',
      'Env for all agents',
      'Default agent',
      'Model for workers',
      'Intake agent',
      'Plan prompt',
      'Snap basket prompt',
      'Agent rights',
      'Enhance vague items',
      'Enhance prompt',
      'Groom prompt',
      'Tell me about a question',
      'AI checks on quiet sessions',
    ],
    view: Agents,
  },
  accounts: {
    rows: [
      'New account',
      'Secret',
      'Limits',
      'Warn at',
      'Price',
      'Pacing',
      'Stop at',
      'Import wrapper scripts',
    ],
    view: Accounts,
  },
  prices: { rows: ['Rate card', 'New card', 'Import JSON', 'Models with no price'], view: Prices },
  ai: {
    rows: [
      'Engine',
      'API key',
      'Extra context',
      'Session status',
      'Explain failures',
      'Morning digest',
      'Tidy the text',
    ],
    view: AI,
  },
  approvals: {
    rows: [
      'Approve tool calls by rule',
      'Always ask me',
      'Keep going',
      'Tell the agent to go on',
      'Start again after a usage limit',
    ],
    view: Approvals,
  },
}

import type { Parts } from '../frame/pages'
import { Alerts } from './Alerts'
import { General } from './General'
import { Logs } from './Logs'
import { Projects } from './Projects'
import { Repos } from './Repos'
import { Vendors } from './Vendors'
import './general.css'

export const general: Parts<'general' | 'projects' | 'repos' | 'vendors' | 'alerts' | 'logs'> = {
  general: {
    rows: [
      'Theme',
      'First page',
      'One row per workflow',
      'Items per project',
      'Hide done items',
      'List sub-items as rows',
      'Reopen a done parent with open sub-items',
      'Check trackers every',
      'New item from any app',
      'Put the clipboard text in the description',
      'Write the title with AI at once',
      'Create an intake item by default',
      'File limit without intake',
      'Prompt with an intake item',
      'Prompt with files only',
      'Send the basket with',
      'Keep sent baskets',
      'Code viewer (Arbor)',
      'Default design system',
      'Daemon version',
    ],
    view: General,
  },
  projects: {
    rows: ['Tracked projects', 'Artifacts go to', 'Link an item to code when', 'Write back to the trackers'],
    view: Projects,
  },
  repos: { rows: ['Watched repositories', 'Add owner/repo', 'Folders on this machine'], view: Repos },
  vendors: {
    rows: ['Vendor accounts', 'Add a vendor', 'Token', 'Cloud', 'Webhooks', 'Keep events for'],
    view: Vendors,
  },
  alerts: {
    rows: [
      'An agent asks',
      'A run fails',
      'Work is ready to review',
      'Quiet hours',
      'Test',
      'Allow notices in this browser',
      'CI runs',
      'Tracker items',
      'Agents and mentions',
      'Project overrides',
      'Cloud alerts',
      'Channels',
      'Recent alerts',
    ],
    view: Alerts,
  },
  logs: { rows: ['Problems', 'Search the log', 'Detail'], view: Logs },
}

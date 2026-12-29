import type { FunctionComponent } from 'preact'
import type { RouteProps } from '../../../shell/registry'

// The settings pages in the order of the side list. "{machine}" is the machine of the daemon.
export const PAGES = [
  { id: 'general', title: 'General', answer: '' },
  { id: 'projects', title: 'Projects', answer: 'Each project links a tracker project to its repositories.' },
  { id: 'repos', title: 'Repositories', answer: 'OverSire finds them in your folders.' },
  {
    id: 'vendors',
    title: 'Vendors',
    answer: 'The fields come from each vendor. A token stays in the secret store of the home machine.',
  },
  { id: 'agents', title: 'Agents', answer: 'OverSire finds the agent programs of each machine.' },
  {
    id: 'accounts',
    title: 'Accounts',
    answer: 'OverSire starts a session on the account with the most room.',
  },
  {
    id: 'prices',
    title: 'Prices',
    answer: 'Dollars for one million tokens. The cost of an item uses these prices.',
  },
  {
    id: 'ai',
    title: 'AI for short jobs',
    answer: 'OverSire uses it for the triage, the cause of a failed run and the summary.',
  },
  { id: 'mcp', title: 'MCP', answer: 'An AI client uses MCP to read and change your work in OverSire.' },
  {
    id: 'alerts',
    title: 'Alerts',
    answer: 'A notice always has the same buttons in the browser and in the menu bar.',
  },
  { id: 'approvals', title: 'Approvals', answer: 'A rule answers for you. All other commands wait for you.' },
  {
    id: 'runbooks',
    title: 'Runbooks and queue',
    answer: 'A runbook is a list of steps. A gate stops until its check passes.',
  },
  {
    id: 'machines',
    title: 'Machines',
    answer: 'Your machines talk over Tailscale. The home machine keeps the data.',
  },
  { id: 'logs', title: 'Logs', answer: 'The last lines of the daemon on {machine}.' },
] as const

export type Page = (typeof PAGES)[number]
export type PageId = Page['id']
// What a part folder gives for each of its pages. The search finds each row title.
export type Parts<K extends PageId> = Record<K, { rows: string[]; view: FunctionComponent<RouteProps> }>

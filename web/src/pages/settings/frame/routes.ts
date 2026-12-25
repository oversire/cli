import { PAGES, type PageId } from './pages'

// The paths of the app that have a different page here. Old links in tracker items use them.
const OLD: [path: string, page: PageId][] = [
  ['notifications', 'alerts'],
  ['projects/repos', 'repos'],
  ['projects/linking', 'projects'],
  ['agents/approvals', 'approvals'],
  ['agents/prices', 'prices'],
  ['agents/accounts', 'accounts'],
  ['agents/pacing', 'accounts'],
  ['agents/queue', 'runbooks'],
]

export type SettingsPath = { path: string; redirect: string } | { path: string; page: (typeof PAGES)[number] }

// A page ignores a third path part.
export const SETTINGS_PATHS: SettingsPath[] = [
  { path: 'settings', redirect: 'settings/general' },
  ...OLD.map(([path, page]) => ({ path: `settings/${path}`, redirect: `settings/${page}` })),
  ...PAGES.map((page) => ({ path: `settings/${page.id}/:rest?`, page })),
]

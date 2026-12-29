import type { PageArea, PaletteItem, Route } from '../../shell/registry'
import { agents } from './agents'
import { Frame } from './frame/Frame'
import { PAGES, type PageId, type Parts } from './frame/pages'
import { SETTINGS_PATHS } from './frame/routes'
import { general } from './general'
import { machines } from './machines'
import { mcp } from './mcp'
import { ProjectSettings } from './project'
import './settings.css'

const parts: Parts<PageId> = { ...general, ...agents, ...mcp, ...machines }

const routes: Route[] = SETTINGS_PATHS.map((r) => {
  if (!('page' in r)) return r
  const { page } = r
  const View = parts[page.id].view
  return {
    path: r.path,
    nav: page.id === 'machines' ? 'machines' : 'settings',
    view: (props) => (
      <Frame page={page}>
        <View {...props} />
      </Frame>
    ),
  }
})

// The search of the settings: each page and each row title.
const found: PaletteItem[] = PAGES.flatMap((page) => {
  const item = { icon: 'gear' as const, to: `settings/${page.id}` }
  return [
    { ...item, id: page.id, title: page.title },
    ...parts[page.id].rows.map((row) => ({ ...item, id: `${page.id}:${row}`, title: row, key: page.title })),
  ]
})

export const area: PageArea = {
  routes,
  nav: [
    { id: 'machines', to: 'settings/machines', label: 'Machines', icon: 'mac', section: 'foot', order: 10 },
    { id: 'settings', to: 'settings', label: 'Settings', icon: 'gear', section: 'foot', order: 20 },
  ],
  tabs: [
    { slot: 'project', id: 'settings', label: 'Settings', order: 90, view: ProjectSettings, ownPane: true },
  ],
  sources: [{ group: 'Settings', items: async () => found }],
}

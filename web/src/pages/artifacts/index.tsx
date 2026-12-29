import { get } from '../../api/client'
import { session } from '../../api/session'
import type { ArtifactsPage } from '../../api/wire/artifact'
import type { PageArea } from '../../shell/registry'
import { ArtifactsPageView, ItemArtifacts } from './list'
import { kindOf, openRow } from './state'
import { ArtifactView } from './view'

export const area: PageArea = {
  routes: [
    { path: 'artifacts/:project?', view: ArtifactsPageView, nav: 'artifacts' },
    { path: 'artifacts/view/:id', view: ArtifactView, nav: 'artifacts', fills: true },
  ],
  tabs: [{ slot: 'item', id: 'artifacts', label: 'Artifacts', order: 55, view: ItemArtifacts }],
  nav: [{ id: 'artifacts', to: 'artifacts', label: 'Artifacts', icon: 'art', section: 'main', order: 70 }],
  // The palette opens a page of the app: an artifact of a member shows as the one row of the list.
  sources: [
    {
      group: 'Artifacts',
      items: async (signal) => {
        const page = await get<ArtifactsPage>('/v1/artifacts', { query: { all: 1 }, signal })
        return page.artifacts.map((a) => {
          const open = openRow(a, session.peek()?.machine)
          return {
            id: `${a.machine}:${a.id}`,
            title: a.title || a.name,
            icon: kindOf(a.kind ?? 'html').icon,
            to: 'to' in open ? open.to : `artifacts?id=${encodeURIComponent(a.id)}`,
          }
        })
      },
    },
  ],
}

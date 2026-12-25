import { get } from '../../api/client'
import type { ArtifactsPage } from '../../api/wire/artifact'
import type { PageArea } from '../../shell/registry'
import { ArtifactsPageView, ItemArtifacts } from './list'
import { kindOf } from './state'

export const area: PageArea = {
  routes: [{ path: 'artifacts/:project?', view: ArtifactsPageView, nav: 'artifacts' }],
  tabs: [{ slot: 'item', id: 'artifacts', label: 'Artifacts', order: 55, view: ItemArtifacts }],
  nav: [{ id: 'artifacts', to: 'artifacts', label: 'Artifacts', icon: 'art', section: 'main', order: 70 }],
  // The palette opens a page of the app, so a result shows the list with its one row.
  sources: [
    {
      group: 'Artifacts',
      items: async (signal) => {
        const page = await get<ArtifactsPage>('/v1/artifacts', { query: { all: 1 }, signal })
        return page.artifacts.map((a) => ({
          id: `${a.machine}:${a.id}`,
          title: a.title || a.name,
          icon: kindOf(a.kind ?? 'html').icon,
          to: `artifacts?id=${encodeURIComponent(a.id)}`,
        }))
      },
    },
  ],
}

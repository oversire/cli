import type { PageArea } from '../../shell/registry'
import { ArtifactsPageView } from './list'

export const area: PageArea = {
  routes: [{ path: 'artifacts/:project?', view: ArtifactsPageView, nav: 'artifacts' }],
  nav: [{ id: 'artifacts', to: 'artifacts', label: 'Artifacts', icon: 'art', section: 'main', order: 70 }],
}

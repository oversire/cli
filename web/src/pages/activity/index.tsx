import type { PageArea } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { Activity } from './Activity'

export const area: PageArea = {
  routes: [{ path: 'activity', view: Activity, nav: 'activity' }],
  nav: [{ id: 'activity', to: 'activity', label: 'Activity', icon: 'clock', section: 'views', order: 10 }],
  commands: [{ id: 'activity.go', title: 'Go to Activity', icon: 'clock', run: () => navigate('activity') }],
}

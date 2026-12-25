import { computed } from '@preact/signals'
import type { PageArea } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { CI } from './ci'
import { Finding, Findings } from './findings'
import { findingCounts } from './frame'
import { Load } from './load'
import { Overview } from './overview'
import { Usage } from './usageTab'

const VIEWS = [
  { path: 'insights', title: 'Insights', view: Overview },
  { path: 'insights/ci', title: 'Insights: CI', view: CI },
  { path: 'insights/load', title: 'Insights: Test load', view: Load },
  { path: 'insights/findings', title: 'Insights: Findings', view: Findings },
  { path: 'insights/usage', title: 'Insights: Usage', view: Usage },
]

// The badge counts the new findings. The read starts when the sidebar first shows it.
const counts = findingCounts('')
let used = false
const badge = computed(() => {
  if (!used) {
    used = true
    queueMicrotask(() => counts.use())
  }
  const n = counts.data.value?.counts?.new
  return n ? { count: n, label: `${n} new findings` } : undefined
})

export const area: PageArea = {
  routes: [
    ...VIEWS.map((v) => ({ path: v.path, view: v.view, nav: 'insights' })),
    { path: 'insights/ci/:org/:repo', view: CI, nav: 'insights' },
    { path: 'insights/findings/:id', view: Finding, nav: 'insights' },
  ],
  nav: [
    { id: 'insights', to: 'insights', label: 'Insights', icon: 'stats', section: 'main', order: 80, badge },
  ],
  commands: VIEWS.map((v) => ({
    id: v.path,
    title: `Go to ${v.title}`,
    icon: 'stats',
    run: () => navigate(v.path),
  })),
}

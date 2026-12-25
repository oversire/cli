import { computed } from '@preact/signals'
import type { Badge, PageArea } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { delayed, needsNow, questions } from './data'
import { Home } from './Home'
import { waiting } from './model'

// Leaving the tab sends each answer that waits.
if (typeof document !== 'undefined') {
  document.addEventListener(
    'visibilitychange',
    () => document.visibilityState === 'hidden' && delayed.flush(),
  )
  addEventListener('pagehide', () => delayed.flush())
}

let release: (() => void) | undefined

// The needs load while the navigation shows its count.
const badge = computed<Badge | undefined>(
  () => {
    const needs = needsNow.data.value
    if (!needs) return undefined
    const count = waiting(needs, questions.data.value?.questions ?? [], delayed.held.value)
    return count > 0 ? { count, state: 'you', label: `${count} wait for you` } : undefined
  },
  {
    watched: () => queueMicrotask(() => (release ??= needsNow.use())),
    unwatched: () => {
      release?.()
      release = undefined
    },
  },
)

export const area: PageArea = {
  routes: [
    { path: '', view: Home, nav: 'home' },
    { path: 'inbox', redirect: '' },
  ],
  nav: [{ id: 'home', to: '', label: 'Home', icon: 'home', section: 'main', order: 10, badge }],
  commands: [{ id: 'home.go', title: 'Go to Home', icon: 'home', keys: 'g h', run: () => navigate('') }],
}

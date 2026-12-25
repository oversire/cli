import type { ComponentChildren } from 'preact'
import { session } from '../../../api/session'

// The controls that only a browser on the home machine can use: vendor tokens, the AI key, the cloud.
export function HomeOnly({ children }: { children: ComponentChildren }) {
  const s = session.value
  if (s?.local && s.machine === s.home) return <>{children}</>
  return <span class="s m">Do this on the home machine</span>
}

import { computed, type ReadonlySignal, signal } from '@preact/signals'
import { ApiError, get } from './client'
import type { WebSession } from './wire/web'

const value = signal<WebSession | undefined>(undefined)
// What this browser is. It has no value until the daemon gives access.
export const session: ReadonlySignal<WebSession | undefined> = value
// A page hides each write control when this is false. The daemon refuses the write too.
export const canWrite: ReadonlySignal<boolean> = computed(() => value.value?.access === 'full')

export async function loadSession(): Promise<WebSession> {
  try {
    const answer = await get<WebSession>('/v1/web/session')
    value.value = answer
    return answer
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) value.value = undefined
    throw err
  }
}

// The page of a ticket, a project or an intake item of the built-in store. It has no tracker to open.
export const inOversire = (url: string): boolean => /\/ui\/(item|project|intake)\/[^/]+$/.test(url)

export type Home = { name: string; url?: string }

// The home of a 409 answer of a machine that is not the home. Only a web address makes a link.
export function movedHome(err: unknown): Home | undefined {
  if (!(err instanceof ApiError) || err.status !== 409) return undefined
  const { home, homeUrl } = (err.body ?? {}) as { home?: unknown; homeUrl?: unknown }
  if (typeof home !== 'string') return undefined
  if (typeof homeUrl !== 'string' || !/^https?:\/\//.test(homeUrl)) return { name: home }
  return { name: home, url: homeUrl }
}

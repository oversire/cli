// The data and the writes of the intake pages.
import { computed } from '@preact/signals'
import { useEffect } from 'preact/hooks'
import { ApiError, errorText, get, send } from '../../api/client'
import { type Resource, resource } from '../../api/resource'
import { session } from '../../api/session'
import type { AppCallResult } from '../../api/wire/app-call'
import type { GroomView } from '../../api/wire/groom'
import type { EnhanceView, IntakeList } from '../../api/wire/intake'
import type { ItemList } from '../../api/wire/work'
import type { Badge } from '../../shell/registry'
import { toast } from '../../ui/toast'
import { type Call, headline } from './triage'

const LIVE = { mirror: true, store: true, poke: true } as const

export async function read<T>(id: string, args: object, signal?: AbortSignal): Promise<T> {
  const query = { args: JSON.stringify(args) }
  const r = await get<AppCallResult>(`/v1/actions/${id}`, signal ? { query, signal } : { query })
  if (r.status !== 'ok') throw new ApiError(409, r.summary, r)
  return r.data as T
}

// Sends a write. A write that did not run gives a notice and undefined.
export async function run(call: Call): Promise<AppCallResult | undefined> {
  try {
    const r = await send<AppCallResult>('POST', `/v1/actions/${call.id}`, { args: call.args })
    if (r.status === 'ok') return r
    toast({ title: r.summary, state: 'fail' })
  } catch (err) {
    toast({ title: errorText(err), state: 'fail' })
  }
  return undefined
}

export function useLive<T>(r: Resource<T>): Resource<T> {
  useEffect(() => r.use(), [r])
  return r
}

export const intakeList = () =>
  resource('intake:list', (signal) => read<IntakeList>('intake.list', { limit: 200 }, signal), LIVE)

// One item with its body, labels, files and pictures.
export const intakeItem = (project: string, id: string) =>
  resource(
    `intake:item:${project}:${id}`,
    (signal) => read<IntakeList>('intake.list', { project, id, detail: true }, signal),
    LIVE,
  )

export const enhanceView = (target: string) =>
  resource(
    `intake:enhance:${target}`,
    (signal) => read<EnhanceView>('enhance.show', { target }, signal),
    LIVE,
  )

// For an item with no Enhance: there is nothing to read.
export const noEnhance = () =>
  resource<EnhanceView | undefined>('intake:no-enhance', async () => undefined, {})

// The items that a merge can go into.
export const openItems = (project: string) =>
  resource(
    `intake:items:${project}`,
    (signal) =>
      read<ItemList>('item.list', { project, group: 'todo,progress,review,blocked', limit: 200 }, signal),
    { mirror: true },
  )

// The projects and if each one has an intake.
export const projects = () => groomView({})

export const groomView = (args: { project?: string; intakeOnly?: boolean; label?: string }) =>
  resource(
    `intake:groom:${JSON.stringify(args)}`,
    (signal) => read<GroomView>('groom.show', args, signal),
    LIVE,
  )

let released: Promise<() => void> | undefined

// It reads the list only while the sidebar shows it, and only when the browser has access.
export const intakeBadge = computed(
  (): Badge | undefined => {
    const n = session.value ? (intakeList().data.value?.total ?? 0) : 0
    return n ? { count: n, label: headline(n) } : undefined
  },
  {
    watched: () => {
      // A load sets signals, and a computed must not.
      released = Promise.resolve().then(() => intakeList().use())
    },
    unwatched: () => void released?.then((release) => release()),
  },
)

const blobs = new Map<string, Promise<string | undefined>>()

async function blobURL(path: string): Promise<string | undefined> {
  // An <img> sends no CSRF header, so the page reads the bytes.
  const res = await fetch(path, { headers: { 'X-OverSire-CSRF': '1' } })
  return res.ok ? URL.createObjectURL(await res.blob()) : undefined
}

// The `image` of Markdown for the pictures of an intake item.
export function pictures(images: Record<string, string> = {}) {
  return (src: string): Promise<string | undefined> => {
    const path = images[src]
    if (!path) return Promise.resolve(undefined)
    let url = blobs.get(path)
    if (!url) {
      url = blobURL(path)
      blobs.set(path, url)
    }
    return url
  }
}

// The reads and writes of the project settings.
import { ApiError, errorText, get, headers, send } from '../../../api/client'
import { type Resource, useResource } from '../../../api/resource'
import { session } from '../../../api/session'
import type { AppCallResult } from '../../../api/wire/app-call'
import { toast } from '../../../ui/toast'
import { outcome } from '../frame/book'

export async function readAction<T>(id: string, args: object, signal?: AbortSignal): Promise<T> {
  const query = { args: JSON.stringify(args) }
  const r = await get<AppCallResult>(`/v1/actions/${id}`, signal ? { query, signal } : { query })
  if (r.status !== 'ok') throw new ApiError(409, r.summary, r)
  return r.data as T
}

// The answer of an action of one project. A write of the daemon gives a "mirror" or a "store" frame.
export function useProjectRead<T>(id: string, project: string): Resource<T> {
  return useResource(`pset:${id}:${project}`, (signal) => readAction<T>(id, { project }, signal), [
    'state/feed',
    'state/store',
  ])
}

const failed = (err: unknown) => toast({ title: 'Not saved', body: errorText(err), state: 'fail' })

// Sends a write of an action and shows its toast. Gives true when it ran.
export async function run(id: string, args: object): Promise<boolean> {
  try {
    const answer = await send<AppCallResult>('POST', `/v1/actions/${id}`, { args })
    toast(outcome(answer, session.value?.home ?? ''))
    return answer.status === 'ok'
  } catch (err) {
    failed(err)
    return false
  }
}

// Sends a write of a route and shows its toast. Gives true when the daemon took it.
export async function save(write: () => Promise<unknown>, done: string): Promise<boolean> {
  try {
    await write()
    toast({ title: done, state: 'pass' })
    return true
  } catch (err) {
    failed(err)
    return false
  }
}

const icon = (project: string) => `/v1/projects/${encodeURIComponent(project)}/icon` as const

// The client sends and reads only JSON, so the image calls use fetch with the same header.
async function image(path: string, init: RequestInit): Promise<Response> {
  const res = await fetch(path, {
    ...init,
    headers: headers(init.headers as Record<string, string> | undefined),
  })
  if (!res.ok && res.status !== 404) {
    const body = (await res.json().catch(() => ({}))) as { error?: string }
    throw new ApiError(res.status, body.error ?? `HTTP ${res.status}`)
  }
  return res
}

export const hasUpload = async (project: string, signal: AbortSignal): Promise<boolean> =>
  (await image(`${icon(project)}?source=upload`, { signal })).ok

export const putUpload = (project: string, png: Blob) =>
  image(icon(project), { method: 'PUT', headers: { 'Content-Type': 'image/png' }, body: png })

export const removeUpload = (project: string) => send('DELETE', icon(project))

// Draws a picture, also an SVG, on a canvas of 128 px. An img element runs no script of an SVG.
export async function png128(file: File): Promise<Blob> {
  const url = URL.createObjectURL(file)
  try {
    const img = new Image()
    img.src = url
    await img.decode()
    const canvas = document.createElement('canvas')
    canvas.width = 128
    canvas.height = 128
    const [w, h] = [img.naturalWidth || 128, img.naturalHeight || 128]
    const scale = 128 / Math.max(w, h)
    canvas
      .getContext('2d')
      ?.drawImage(img, (128 - w * scale) / 2, (128 - h * scale) / 2, w * scale, h * scale)
    return await new Promise((done, fail) =>
      canvas.toBlob((b) => (b ? done(b) : fail(new Error('The image did not convert.'))), 'image/png'),
    )
  } finally {
    URL.revokeObjectURL(url)
  }
}

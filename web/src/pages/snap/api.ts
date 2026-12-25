// The reads and the writes of the Snap basket pages.

import { useEffect, useState } from 'preact/hooks'
import { ApiError, errorText, get, send } from '../../api/client'
import { type Resource, useResource } from '../../api/resource'
import type { AppCallResult } from '../../api/wire/app-call'
import type { EventFrame } from '../../api/wire/event'
import type {
  SnapAdded,
  SnapBasket,
  SnapKind,
  SnapList,
  SnapSend,
  SnapSendResult,
  SnapSet,
} from '../../api/wire/snap'
import type { ProjectList } from '../../api/wire/work'
import { scaled } from './model'

// The largest side of a photo. A larger picture does not go to a ticket.
const PHOTO_SIDE = 2048

const snapPath = (id: string, tail = ''): `/v1/${string}` => `/v1/snaps/${encodeURIComponent(id)}${tail}`

// A new row of the events table that is about a basket.
const snapRow = (frame: Record<string, unknown>) => {
  const e = (frame as unknown as EventFrame).event
  return !e || e.kind.startsWith('snap.')
}

export const useBaskets = (): Resource<SnapList> =>
  useResource('snaps', (signal) => get<SnapList>('/v1/snaps', { signal }), { event: snapRow })

export const useBasket = (id: string): Resource<SnapBasket> =>
  useResource(`snap:${id}`, (signal) => get<SnapBasket>(snapPath(id), { signal }), { event: snapRow })

export const putBasket = (id: string) => (body: SnapSet) => send<SnapBasket>('PUT', snapPath(id), body)

export const removeBasket = (id: string) => send<unknown>('DELETE', snapPath(id))

export const sendBasket = (id: string, body: SnapSend) =>
  send<SnapSendResult>('POST', snapPath(id, '/send'), body)

export async function projectKeys(signal: AbortSignal): Promise<string[]> {
  const r = await get<AppCallResult>('/v1/actions/project.list', { signal })
  if (r.status !== 'ok') throw new ApiError(409, r.summary, r)
  return (r.data as ProjectList).projects.map((p) => p.identifier).sort()
}

// An <img> or a link sends no CSRF header, so the page reads the bytes.
export async function picture(basket: string, shot: string, rendered = false): Promise<Blob> {
  const path = snapPath(basket, `/shots/${encodeURIComponent(shot)}/image${rendered ? '?rendered=1' : ''}`)
  const res = await fetch(path, { headers: { 'X-OverSire-CSRF': '1' } })
  if (!res.ok) throw new ApiError(res.status, 'The picture did not load.')
  return res.blob()
}

const urls = new Map<string, Promise<string>>()

// The blob URL of a whole picture. A picture does not change.
export function usePicture(basket: string, shot: string): { url?: string; error?: string } {
  const [state, setState] = useState<{ key: string; url?: string; error?: string }>({ key: '' })
  const key = `${basket}/${shot}`
  useEffect(() => {
    let url = urls.get(key)
    if (!url) {
      url = picture(basket, shot).then((blob) => URL.createObjectURL(blob))
      urls.set(key, url)
      url.catch(() => urls.delete(key))
    }
    let live = true
    url.then(
      (u) => live && setState({ key, url: u }),
      (err) => live && setState({ key, error: errorText(err) }),
    )
    return () => {
      live = false
    }
  }, [basket, shot, key])
  return state.key === key ? state : {}
}

// Saves each screenshot as the daemon renders it: with the crop and the marks.
export async function download(basket: SnapBasket): Promise<void> {
  for (const [i, shot] of basket.shots.entries()) {
    const url = URL.createObjectURL(await picture(basket.id, shot.id, true))
    const a = document.createElement('a')
    a.href = url
    a.download = `snap-${i + 1}.png`
    a.click()
    URL.revokeObjectURL(url)
  }
}

function draw(source: CanvasImageSource, width: number, height: number): Promise<Blob> {
  const canvas = document.createElement('canvas')
  canvas.width = width
  canvas.height = height
  canvas.getContext('2d')?.drawImage(source, 0, 0, width, height)
  return new Promise((done, fail) =>
    canvas.toBlob((blob) => (blob ? done(blob) : fail(new Error('The browser did not make the picture.')))),
  )
}

// The daemon drops the turn of a camera photo. The browser applies it here.
async function turned(file: Blob): Promise<Blob> {
  const image = await createImageBitmap(file)
  const size = scaled(image, PHOTO_SIDE)
  return draw(image, size.width, size.height)
}

export async function upload(file: Blob, kind: SnapKind, basket?: string): Promise<SnapAdded> {
  const body = file.type === 'image/jpeg' ? await turned(file) : file
  const query = new URLSearchParams({ kind, ...(basket && { basket }) })
  const res = await fetch(`/v1/snaps/shots?${query}`, {
    method: 'POST',
    headers: { 'Content-Type': body.type, 'X-OverSire-CSRF': '1' },
    body,
  })
  const answer = (await res.json().catch(() => undefined)) as SnapAdded & { error?: string }
  if (!res.ok) throw new ApiError(res.status, answer?.error ?? `HTTP ${res.status}`)
  return answer
}

// A browser gives the screen only to a secure page.
export const canCapture = () => window.isSecureContext && !!navigator.mediaDevices?.getDisplayMedia

// One picture of the screen or the window that the user picks in the browser.
export async function capture(): Promise<Blob> {
  const stream = await navigator.mediaDevices.getDisplayMedia({ video: true })
  try {
    const video = document.createElement('video')
    video.muted = true
    video.srcObject = stream
    await video.play()
    return await draw(video, video.videoWidth, video.videoHeight)
  } finally {
    for (const track of stream.getTracks()) track.stop()
  }
}

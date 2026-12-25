// The looks of the projects and the object URLs of their images.
import { ApiError, get, headers } from './client'
import { type Resource, useResource } from './resource'
import type { ProjectLook, ProjectLooks } from './wire/project-look'

export type Look = ProjectLook & { image?: string } // an object URL

let images = new Map<string, string>() // key and rev to object URL

// The client reads only JSON, and an img element sends no CSRF header.
async function image(key: string, signal: AbortSignal): Promise<string> {
  const res = await fetch(`/v1/projects/${encodeURIComponent(key)}/icon`, {
    headers: headers(undefined, signal),
    signal,
  })
  if (!res.ok) throw new ApiError(res.status, `HTTP ${res.status}`)
  return URL.createObjectURL(await res.blob())
}

async function load(signal: AbortSignal): Promise<Record<string, Look>> {
  const looks = await get<ProjectLooks>('/v1/project-looks', { signal })
  const used = new Map<string, string>()
  const out: Record<string, Look> = {}
  await Promise.all(
    Object.entries(looks).map(async ([key, look]) => {
      out[key] = look
      if (look.mark !== 'image') return
      const id = `${key}@${look.rev}`
      // An image that does not load leaves the letter.
      const url = images.get(id) ?? (await image(key, signal).catch(() => undefined))
      if (!url) return
      used.set(id, url)
      out[key] = { ...look, image: url }
    }),
  )
  for (const [id, url] of images) if (!used.has(id)) URL.revokeObjectURL(url)
  images = used
  return out
}

export function useLooks(): Resource<Record<string, Look>> {
  return useResource('project-looks', load, ['state/looks'])
}

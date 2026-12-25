// The bytes of /v1 routes. An <img> and an <a> send no CSRF header, so the page reads the bytes.
import { ApiError, headers } from './client'

export async function blobURL(path: string): Promise<string> {
  const res = await fetch(path, { headers: headers() })
  if (res.ok) return URL.createObjectURL(await res.blob())
  const body = (await res.json().catch(() => undefined)) as { error?: string } | undefined
  throw new ApiError(res.status, body?.error ?? `HTTP ${res.status}`, body)
}

// The path and query of a file that the home keeps. A linked tracker gives a different address.
export function homeFile(url: string): string | undefined {
  // The page can have a different host from the one in the address.
  const at = new URL(url, 'http://home')
  return at.pathname.startsWith('/v1/item-files/') ? at.pathname + at.search : undefined
}

const shown = new Map<string, Promise<string | undefined>>()

// The `image` of Markdown for the pictures of an item: `images` of an item view or an intake row.
export function pictures(images: Record<string, string> = {}) {
  return (src: string): Promise<string | undefined> => {
    const path = images[src]
    if (!path) return Promise.resolve(undefined)
    let url = shown.get(path)
    if (!url) {
      url = blobURL(path).catch(() => undefined)
      shown.set(path, url)
    }
    return url
  }
}

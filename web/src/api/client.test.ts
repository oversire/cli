import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError, batch, causes, errorText, get, newTrace, send, streamURL } from './client'

afterEach(() => vi.unstubAllGlobals())

function answer(status: number, body: string | null) {
  const fetch = vi.fn(async (_url: string, _init: RequestInit) => new Response(body, { status }))
  vi.stubGlobal('fetch', fetch)
  return fetch
}

describe('get and send', () => {
  it('builds the query and gives the body', async () => {
    const fetch = answer(200, '{"n":1}')
    await expect(get('/v1/a', { query: { x: 1, y: ['a', 'b'], z: undefined, t: true } })).resolves.toEqual({
      n: 1,
    })
    expect(fetch.mock.calls[0]?.[0]).toBe('/v1/a?x=1&y=a&y=b&t=true')
  })

  it('sends a batch again with the same id while the home has more', async () => {
    let more = true
    const fetch = vi.fn(async (_url: string, _init: RequestInit) => {
      const body = JSON.stringify({ status: 'ok', data: { more } })
      more = false
      return new Response(body)
    })
    vi.stubGlobal('fetch', fetch)
    await expect(batch([{ action: 'item.start', args: { key: 'A-1' } }])).resolves.toMatchObject({
      status: 'ok',
    })
    const [first, second] = fetch.mock.calls.map((c) => c[1].body)
    expect(second).toBe(first)
    expect(fetch).toHaveBeenCalledTimes(2)
  })

  it('sends JSON and reads a 204', async () => {
    const fetch = answer(204, null)
    await expect(send('POST', '/v1/a', {})).resolves.toBeUndefined()
    expect(fetch.mock.calls[0]?.[1]).toMatchObject({
      method: 'POST',
      body: '{}',
      headers: { 'Content-Type': 'application/json', 'X-OverSire-CSRF': '1' },
    })
    await get('/v1/a')
    expect(fetch.mock.calls[1]?.[1]).toMatchObject({ headers: { 'X-OverSire-CSRF': '1' } })
  })

  it('opens the pair page on a 401, one time', async () => {
    const page = new URL('http://mbp:7690/ui/work')
    const replaceState = vi.fn((_state: unknown, _title: string, url: string) => {
      page.pathname = url
    })
    vi.stubGlobal('location', page)
    vi.stubGlobal('history', { replaceState })
    answer(403, '{"error":"no"}')
    await get('/v1/a').catch(() => {})
    expect(replaceState).not.toHaveBeenCalled()
    answer(401, '{"error":"unauthorized"}')
    await get('/v1/a').catch(() => {})
    await get('/v1/a').catch(() => {})
    expect(replaceState.mock.calls.map((c) => c[2])).toEqual(['/ui/pair'])
  })

  it.each([
    [403, '{"error":"origin not allowed"}', 'origin not allowed'],
    [502, 'bad gateway', 'HTTP 502'],
    [200, '<html>', 'The answer is not JSON.'],
  ])('makes an ApiError of status %i', async (status, body, message) => {
    answer(status, body)
    const err = await get('/v1/a').catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect(err).toMatchObject({ status, message })
  })

  it('gives status 0 when there is no connection', async () => {
    vi.stubGlobal('fetch', async () => {
      throw new TypeError('Failed to fetch')
    })
    await expect(get('/v1/a')).rejects.toMatchObject({ status: 0, message: 'Failed to fetch' })
  })

  it('does not change an abort', async () => {
    const abort = new DOMException('stop', 'AbortError')
    vi.stubGlobal('fetch', async () => {
      throw abort
    })
    await expect(get('/v1/a')).rejects.toBe(abort)
  })
})

it('sends one trace for each action of the user, or the trace of the change', async () => {
  const fetch = answer(200, '{}')
  const changed = new AbortController()
  causes.set(changed.signal, 'b'.repeat(32))
  await get('/v1/a')
  await get('/v1/a')
  newTrace()
  await get('/v1/a')
  await get('/v1/a', { signal: changed.signal })
  const sent = fetch.mock.calls.map((c) => (c[1].headers as Record<string, string>).traceparent ?? '')
  for (const h of sent) expect(h).toMatch(/^00-[0-9a-f]{32}-[0-9a-f]{16}-01$/)
  const [first, second, third, fourth] = sent.map((h) => h.split('-')[1])
  expect([second === first, third === first, fourth]).toEqual([true, false, 'b'.repeat(32)])
})

it('gives a stream URL on the host of the page', () => {
  vi.stubGlobal('location', new URL('https://mbp.ts.net/ui/session/1'))
  expect(streamURL('/v1/sessions/1/stream', { schema: 3 })).toBe(
    'wss://mbp.ts.net/v1/sessions/1/stream?schema=3',
  )
  expect(errorText('x')).toBe('x')
})

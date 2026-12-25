import { afterEach, expect, it, vi } from 'vitest'
import { ApiError } from './client'
import { canWrite, inOversire, loadSession, movedHome, session } from './session'

afterEach(() => vi.unstubAllGlobals())

const answer = (status: number, body: object) =>
  vi.stubGlobal('fetch', async () => new Response(JSON.stringify(body), { status }))

it('keeps what the daemon says about this browser', async () => {
  vi.stubGlobal('location', new URL('http://mbp:7690/ui/pair'))
  vi.stubGlobal('history', { replaceState: () => {} })
  expect([session.value, canWrite.value]).toEqual([undefined, false])
  for (const access of ['full', 'answer'] as const) {
    answer(200, { machine: 'mbp', home: 'mbp', local: false, access })
    await loadSession()
    expect([session.value?.access, canWrite.value]).toEqual([access, access === 'full'])
  }
  answer(500, {})
  await expect(loadSession()).rejects.toBeInstanceOf(ApiError)
  expect(session.value?.access).toBe('answer')
  answer(401, {})
  await expect(loadSession()).rejects.toBeInstanceOf(ApiError)
  expect([session.value, canWrite.value]).toEqual([undefined, false])
})

it.each([
  [409, { home: 'mini', homeUrl: 'http://mini:7690/ui/' }, { name: 'mini', url: 'http://mini:7690/ui/' }],
  [409, { home: 'mini', homeUrl: 'javascript:alert(1)' }, { name: 'mini' }],
  [409, { home: 'mini' }, { name: 'mini' }],
  [409, { error: 'Port in use.' }, undefined],
  [403, { home: 'mini' }, undefined],
])('reads the home of a %i answer %o', (status, body, home) => {
  expect(movedHome(new ApiError(status, 'no', body))).toEqual(home)
})

it.each([
  ['http://mini:7690/ui/item/NOTES-12', true],
  ['http://mini:7690/ui/project/NOTES', true],
  ['https://app.plane.so/acme/browse/CAR-42/', false],
])('tells if %s is a page of OverSire', (url, own) => {
  expect(inOversire(url)).toBe(own)
})

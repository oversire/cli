import { afterEach, describe, expect, it, vi } from 'vitest'
import { Pairing } from './code'

afterEach(() => vi.unstubAllGlobals())

function answers(...list: [number, string][]) {
  const fetch = vi.fn(async (_url: string, _init: RequestInit) => {
    const [status, body] = list.shift() ?? [200, '{}']
    return new Response(body, { status })
  })
  vi.stubGlobal('fetch', fetch)
  return fetch
}

const EMPTY = ['', '', '', '', '', '']

it('no-code-from-url: starts empty and sends nothing', async () => {
  vi.stubGlobal('location', new URL('http://mbp:7690/ui/pair?code=048213&access=full#048213'))
  const fetch = answers()
  const pairing = new Pairing()
  expect([pairing.step.value, pairing.digits.value]).toEqual(['code', EMPTY])
  await expect(pairing.next()).resolves.toBe(0)
  expect(fetch).not.toHaveBeenCalled()
})

describe('the digit fields', () => {
  it.each([
    // [fields before, field, text, fields after, focus]
    ['', 0, '4', '4', 1],
    ['', 0, '048213', '048213', 5],
    ['12', 2, '048213', '048213', 5],
    ['', 3, '78', '   78', 5],
    ['048213', 5, '9', '048219', 5],
    ['04', 1, '', '0', 1],
    ['04', 1, 'x', '0', 1],
    ['', 0, '048-213 ', '048213', 5],
  ])('after %o, field %i takes %o', (before, field, text, after, focus) => {
    const fields = (s: string) => EMPTY.map((_, i) => (s[i] ?? '').trim())
    const pairing = new Pairing()
    pairing.digits.value = fields(before)
    expect(pairing.type(field, text)).toBe(focus)
    expect(pairing.digits.value).toEqual(fields(after))
  })

  it('goes back with Backspace only from an empty field', () => {
    const pairing = new Pairing()
    pairing.type(0, '4')
    expect([pairing.back(1), pairing.back(0), pairing.back(3)]).toEqual([0, undefined, 2])
  })
})

it('sends the code and the access one time, and goes back after a wrong code', async () => {
  const fetch = answers(
    [403, '{"error":"The code is wrong or old."}'],
    [429, '{"error":"Too many tries."}'],
    [200, '{}'],
  )
  const pairing = new Pairing()
  pairing.type(0, '111111')
  await pairing.next()
  expect([pairing.step.value, pairing.access.value, fetch.mock.calls.length]).toEqual(['access', 'full', 0])
  await pairing.next()
  expect([pairing.step.value, pairing.digits.value, pairing.error.value]).toEqual([
    'code',
    EMPTY,
    'The code is wrong or old.',
  ])

  pairing.type(0, '048213')
  await pairing.next()
  expect(pairing.error.value).toBe('')
  pairing.access.value = 'answer'
  await pairing.next()
  expect([pairing.step.value, pairing.error.value]).toEqual(['access', 'Too many tries.'])
  await Promise.all([pairing.next(), pairing.next()])
  expect([pairing.step.value, fetch.mock.calls.length]).toEqual(['ready', 3])
  expect(fetch.mock.calls[2]?.[0]).toBe('/v1/web/pair')
  expect(fetch.mock.calls[2]?.[1]).toMatchObject({
    method: 'POST',
    body: '{"code":"048213","access":"answer"}',
  })
})

it('loads the page again when the home moved', async () => {
  const reload = vi.fn()
  vi.stubGlobal('location', Object.assign(new URL('http://mbp:7690/ui/pair'), { reload }))
  answers([409, '{"error":"OverSire moved to mini.","home":"mini"}'])
  const pairing = new Pairing()
  pairing.type(0, '048213')
  await pairing.next()
  await pairing.next()
  expect(reload).toHaveBeenCalledOnce()
})

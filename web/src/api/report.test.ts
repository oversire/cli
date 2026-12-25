import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ApiError, get, onCallEnd } from './client'
import { Reporter, reporter } from './report'
import type { WebReports } from './wire/web'

beforeEach(() => vi.useFakeTimers({ now: 1000 }))
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

function start(answer = true) {
  const sent: WebReports[] = []
  const post = vi.fn(async (body: string) => {
    sent.push(JSON.parse(body))
    return answer
  })
  const tell = vi.fn()
  const r = new Reporter(post, globalThis, Date.now, tell)
  const tick = (ms = 5000) => vi.advanceTimersByTimeAsync(ms)
  return { r, post, sent, tell, tick }
}

it('counts the same failure up and sends one batch', async () => {
  const t = start()
  const boom = new TypeError('rows is undefined')
  boom.stack = 'TypeError: rows is undefined\n    at Queue (http://mbp:7690/ui/assets/index-a.js?v=1:12:44)'
  t.r.step('go settings/machines')
  t.r.report('error', boom)
  t.r.report('error', boom)
  t.r.report('error', new ApiError(500, 'told by the client'))
  t.r.report('promise', new DOMException('stop', 'AbortError'))
  t.r.report('error', 'ResizeObserver loop limit exceeded')
  expect(t.sent).toEqual([])
  await t.tick()
  expect(t.sent).toHaveLength(1)
  expect(t.sent[0]?.reports).toMatchObject([
    {
      kind: 'error',
      message: 'TypeError: rows is undefined',
      stack: 'TypeError: rows is undefined\n    at Queue (index-a.js:12:44)',
      count: 2,
      before: ['go settings/machines'],
    },
  ])
})

it('tells the user one time of each different failure that no part shows', () => {
  const t = start()
  for (const err of [
    new ApiError(500, 'Internal'),
    new ApiError(500, 'Internal'),
    new ApiError(409, 'The queue changed.'),
    new ApiError(401, 'Pair again.'),
    new TypeError('rows is undefined'),
    new TypeError('rows is undefined'),
    new DOMException('stop', 'AbortError'),
  ])
    t.r.uncaught('promise', err)
  expect(t.tell.mock.calls.map(([o]) => [o.title, o.body])).toEqual([
    ['Not saved', 'The daemon answered with an error (500). OverSire has the report.'],
    ['Not saved', 'The queue changed.'],
    ['This action did not work', 'OverSire has the report.'],
  ])
})

it('gives the text of a part that stopped', () => {
  const t = start()
  t.r.step('go item/:key/time')
  const boom = new TypeError('spans.map is not a function')
  t.r.report('render', boom, { part: 'item/time' })
  const text = t.r.text('item/time', boom)
  for (const part of ['item/time', 'TypeError: spans.map is not a function', 'before: go item/:key/time'])
    expect(text).toContain(part)
})

it('sends at most 30 reports in a minute and counts the rest', async () => {
  const t = start()
  for (let i = 0; i < 40; i++) t.r.report('error', `e${i}`)
  await t.tick()
  await t.tick()
  expect(t.sent.map((s) => s.reports.length)).toEqual([20, 10])
  expect(t.sent[1]?.dropped).toBe(10)
  await t.tick(60_000)
  t.r.report('error', 'later')
  await t.tick()
  expect(t.sent[2]).toMatchObject({ dropped: 0, reports: [{ message: 'later' }] })
})

it('keeps 50 reports and one lost connection while there is no connection', async () => {
  const t = start()
  t.r.connected(false)
  t.r.called({ call: 'GET /v1/a', status: 0, trace: 't', error: 'Failed to fetch' })
  t.r.called({ call: 'GET /v1/b', status: 0, trace: 't', error: 'Failed to fetch' })
  await t.tick()
  expect(t.post).not.toHaveBeenCalled()
  t.r.connected(true)
  await t.tick()
  expect(t.sent[0]?.reports.map((r) => [r.kind, r.call])).toEqual([['network', 'GET /v1/a']])

  t.r.connected(false)
  for (let i = 0; i < 55; i++) t.r.report('error', `e${i}`)
  t.r.connected(true)
  await t.tick()
  expect(t.sent[1]?.dropped).toBeGreaterThanOrEqual(5)
  expect(t.sent[1]?.reports[0]?.message).toBe('e5')
})

it('keeps the reports that the daemon did not take, and makes no report of that', async () => {
  const t = start(false)
  t.r.called({ call: 'POST /v1/a', status: 403, trace: 't', error: 'no' })
  t.r.called({ call: 'GET /v1/b', status: 502, trace: 'abc', error: 'bad gateway' })
  await t.tick(60_000)
  expect(t.post).toHaveBeenCalledTimes(1)
  await t.r.flush()
  expect(t.sent[1]).toEqual(t.sent[0])
  expect(t.sent[0]).toMatchObject({
    refused: 1,
    reports: [{ kind: 'call', status: 502, trace: 'abc', before: ['POST /v1/a 403', 'GET /v1/b 502'] }],
  })
})

it('reports with its own fetch, and a step of a call has no query', async () => {
  const calls = vi.fn(async (url: string, _init: RequestInit) =>
    url === '/v1/web-reports' ? new Response(null, { status: 204 }) : new Response('{}', { status: 503 }),
  )
  vi.stubGlobal('fetch', calls)
  onCallEnd((end) => reporter.called(end))
  await get('/v1/snaps', { query: { q: 'secret text' } }).catch(() => {})
  await vi.advanceTimersByTimeAsync(5000)
  const post = calls.mock.calls[1]
  expect(post?.[1]).toMatchObject({ method: 'POST', keepalive: true, headers: { 'X-OverSire-CSRF': '1' } })
  expect(JSON.parse(String(post?.[1].body)).reports).toMatchObject([
    { kind: 'call', call: 'GET /v1/snaps', status: 503, before: ['GET /v1/snaps 503'] },
  ])
})

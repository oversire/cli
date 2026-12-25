import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { FakeSocket, fakeSocket } from '../api/fakeSocket'
import { Live } from '../api/live'
import { PageNotices } from './notices'

class FakeNotification {
  static permission: NotificationPermission = 'granted'
  static shown: FakeNotification[] = []
  static requestPermission = async () => (FakeNotification.permission = 'granted')
  onclick: (() => void) | undefined
  closed = false
  constructor(
    readonly title: string,
    readonly options: NotificationOptions,
  ) {
    FakeNotification.shown.push(this)
  }
  close(): void {
    this.closed = true
  }
}

type Told = { title: string; actions?: { label: string; run(): void }[] }

const opened: string[] = []
const calls: string[] = []
const inputs: (() => void)[] = []

beforeEach(() => {
  vi.useFakeTimers({ now: 1000 })
  FakeNotification.permission = 'granted'
  FakeNotification.shown = []
  opened.length = calls.length = inputs.length = 0
  vi.stubGlobal('location', new URL('http://127.0.0.1:7690/ui/'))
  vi.stubGlobal('history', {
    pushState: (_: unknown, __: string, url: string) => opened.push(url),
    replaceState: () => {},
  })
  vi.stubGlobal('Notification', FakeNotification)
  vi.stubGlobal('isSecureContext', true)
  vi.stubGlobal('focus', () => {})
  vi.stubGlobal('addEventListener', (_: string, fn: () => void) => inputs.push(fn))
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    calls.push(`${init.method} ${url} ${init.body}`)
    return new Response(null, { status: 204 })
  })
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

function start() {
  const live = new Live(fakeSocket, globalThis)
  const told: Told[] = []
  const page = new PageNotices(live, (t) => told.push(t))
  page.start()
  live.start()
  const ws = FakeSocket.last()
  ws.open()
  const states = () => ws.sent.filter((m) => m !== 'ping').map((m) => JSON.parse(m))
  const frame = (f: object) => ws.frame(JSON.stringify({ t: 'client', ...f }))
  return { page, told, states, frame }
}

const press = (button: string, path = '/v1/notices/end-1/press') => ({
  method: 'POST',
  path,
  body: { button },
})

const notice = (path?: string) => ({
  type: 'notice',
  notice: {
    id: 'end-1',
    title: 'CI failed',
    subtitle: 'main',
    body: 'Step build',
    route: 'run/a/b/1',
    sound: false,
    buttons: [
      { id: 'logs', label: 'Open logs', route: 'run/a/b/1' },
      { id: 'rerun', label: 'Re-run', call: press('rerun', path) },
      {
        id: 'reply',
        label: 'Reply',
        call: press('reply'),
        input: { field: 'text', placeholder: 'Reply' },
      },
    ],
  },
})

it.each([
  { secure: true, permission: 'granted' as const, notices: true },
  { secure: true, permission: 'default' as const, notices: false },
  { secure: false, permission: 'granted' as const, notices: false },
])('tells the daemon notices=$notices (secure $secure, $permission)', (c) => {
  FakeNotification.permission = c.permission
  vi.stubGlobal('isSecureContext', c.secure)
  const t = start()
  expect(t.states()).toEqual([{ type: 'client', notices: c.notices, links: true, idle: 0 }])
  vi.advanceTimersByTime(30_000)
  expect(t.states()[1].idle).toBe(30)
  for (const input of inputs) input()
  vi.advanceTimersByTime(30_000)
  expect(t.states()[2].idle).toBe(30)
  t.frame(notice())
  expect(FakeNotification.shown).toHaveLength(c.notices ? 1 : 0)
})

it('asks for the permission and tells the daemon', async () => {
  FakeNotification.permission = 'default'
  const t = start()
  expect(await t.page.allow()).toBe(true)
  expect(t.states().at(-1).notices).toBe(true)
})

it('shows a notice, opens its page on a click and closes it', () => {
  const t = start()
  t.frame(notice())
  const [shown] = FakeNotification.shown
  expect([shown?.title, shown?.options]).toEqual([
    'CI failed',
    { body: 'main\nStep build\nChoices: Re-run, Reply', tag: 'end-1', silent: true },
  ])
  shown?.onclick?.()
  expect(opened).toEqual(['/ui/run/a/b/1'])
  // A button that asks for a text is on the page of the notice.
  expect(t.told[0]?.actions?.map((a) => a.label)).toEqual(['Open logs', 'Re-run'])
  if (shown) shown.closed = false
  t.frame({ type: 'noticeRemoved', ids: ['end-1'] })
  expect(shown?.closed).toBe(true)
})

it.each([
  { path: '/v1/notices/end-1/press', want: ['POST /v1/notices/end-1/press {"button":"rerun"}'] },
  { path: 'https://example.com/v1/x', want: [] },
  { path: '//example.com/v1/x', want: [] },
])('a button posts only a route of the daemon: $path', async (c) => {
  const t = start()
  t.frame(notice(c.path))
  FakeNotification.shown[0]?.onclick?.()
  t.told[0]?.actions?.[1]?.run()
  await vi.advanceTimersByTimeAsync(0)
  expect(calls).toEqual(c.want)
})

it('opens the page of a link', () => {
  const t = start()
  t.frame({ type: 'openRoute', open: { path: 'item/OVERSIRE-1', focus: 'r 1' } })
  expect(opened).toEqual(['/ui/item/OVERSIRE-1?focus=r%201'])
})

it('offers a reload for a new version one time', () => {
  const t = start()
  t.page.newVersion('0.3.118')
  t.page.newVersion()
  expect(t.told.map((n) => [n.title, n.actions?.map((a) => a.label)])).toEqual([
    ['OverSire has a new version', ['Reload']],
  ])
})

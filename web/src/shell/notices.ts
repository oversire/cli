// The notices and the link clicks that the daemon sends to this page.
import { effect } from '@preact/signals'
import { errorText, send } from '../api/client'
import { type Live, live } from '../api/live'
import type { ClientState, Notice, NoticeCall } from '../api/wire/notice'
import { toast } from '../ui/toast'
import { navigate } from './router'

const REPORT_EVERY = 30_000

export class PageNotices {
  private readonly shown = new Map<string, Notification>()
  private input = Date.now()
  private offered = false // a reload, for a new version

  constructor(
    private readonly live: Live,
    private readonly tell: typeof toast = toast,
  ) {}

  start(): void {
    this.live.onClient('notice', (m) => m.notice && this.show(m.notice))
    this.live.onClient('noticeRemoved', (m) => this.remove(m.ids ?? []))
    this.live.onClient('openRoute', ({ open }) => {
      if (!open) return
      navigate(open.focus ? `${open.path}?focus=${encodeURIComponent(open.focus)}` : open.path)
    })
    for (const type of ['pointerdown', 'keydown']) {
      addEventListener(type, () => (this.input = Date.now()), { capture: true, passive: true })
    }
    effect(() => {
      if (this.live.connection.value === 'open') this.report()
    })
    setInterval(() => this.report(), REPORT_EVERY)
  }

  // An open tab keeps the old files. Offers a reload, one time.
  newVersion(version?: string): void {
    if (this.offered) return
    this.offered = true
    this.tell({
      title: 'OverSire has a new version',
      ...(version ? { body: version } : {}),
      actions: [{ label: 'Reload', run: () => location.reload() }],
    })
  }

  // Asks the browser for the permission. Call it from a click of the user.
  async allow(): Promise<boolean> {
    if (isSecureContext && 'Notification' in globalThis) await Notification.requestPermission()
    this.report()
    return this.allowed()
  }

  private allowed(): boolean {
    return isSecureContext && 'Notification' in globalThis && Notification.permission === 'granted'
  }

  // The daemon sends each notice and link to one client. This tells it what this page can show.
  private report(): void {
    const state: ClientState = {
      type: 'client',
      notices: this.allowed(),
      links: true,
      idle: Math.floor((Date.now() - this.input) / 1000),
    }
    this.live.send(state)
  }

  private show(n: Notice): void {
    if (!this.allowed()) return
    // A web notification has no buttons: the body gives the choices, and the page has the buttons.
    const choices = n.buttons.filter((b) => b.call).map((b) => b.label)
    const lines = [n.subtitle, n.body, choices.length ? `Choices: ${choices.join(', ')}` : '']
    try {
      const note = new Notification(n.title, {
        body: lines.filter(Boolean).join('\n'),
        tag: n.id,
        silent: !n.sound,
      })
      note.onclick = () => {
        focus()
        note.close()
        navigate(n.route)
        if (choices.length) this.offer(n)
      }
      this.shown.set(n.id, note)
    } catch {
      this.offer(n) // Android permits a notification only from a service worker
    }
  }

  private offer(n: Notice): void {
    const actions = n.buttons
      .filter((b) => !b.input)
      .map(({ label, call, route }) => ({
        label,
        run: () => (call ? void this.post(call) : navigate(route ?? n.route)),
      }))
    this.tell({ title: n.title, body: n.body, actions })
  }

  private async post(call: NoticeCall): Promise<void> {
    // Only a route of this daemon.
    if (!call.path.startsWith('/v1/')) return
    try {
      await send(call.method, call.path as `/v1/${string}`, call.body)
    } catch (err) {
      this.tell({ title: 'The button did not run', body: errorText(err), state: 'fail' })
    }
  }

  private remove(ids: string[]): void {
    for (const id of ids) {
      this.shown.get(id)?.close()
      this.shown.delete(id)
    }
  }
}

export const notices = new PageNotices(live)

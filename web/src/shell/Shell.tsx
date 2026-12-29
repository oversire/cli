import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'
import { ApiError, errorText, send } from '../api/client'
import { connection, live } from '../api/live'
import { reloadLive } from '../api/resource'
import { canWrite, type Home, loadSession, movedHome } from '../api/session'
import { announce, announcement } from '../ui/announce'
import { AskHost } from '../ui/ask'
import { Boundary } from '../ui/Boundary'
import { Button } from '../ui/Button'
import { LinkButton } from '../ui/LinkButton'
import { MenuHost } from '../ui/Menu'
import { PageHead } from '../ui/PageHead'
import { scrollBox } from '../ui/Pane'
import { listKeys } from '../ui/roving'
import { Toasts, toast } from '../ui/toast'
import { Help, helpOpen } from './Help'
import { isEditable, isMac, KeyReader } from './keys'
import { More } from './More'
import { notices } from './notices'
import { Palette, paletteOpen } from './Palette'
import { theme } from './prefs'
import { type PageArea, pageCommands, registry } from './registry'
import { arrival, current, navigate, type ViewState } from './router'
import { ConnectionMark, Sidebar, useDaemon } from './Sidebar'
import { TabBar } from './TabBar'

// The start view, until an area registers the path ''.
function Start() {
  const daemon = useDaemon().data.value
  const last = live.lastFrame.value
  return (
    <div class="pg">
      <PageHead title="Home" answer="This daemon has no page here." />
      <dl class="facts">
        <div>
          <dt>Connection</dt>
          <dd>
            <ConnectionMark />
          </dd>
        </div>
        <div>
          <dt>Last frame</dt>
          <dd>{last ? new Date(last).toLocaleTimeString() : 'None yet'}</dd>
        </div>
        <div>
          <dt>Daemon</dt>
          <dd>{daemon ? `${daemon.machine} · ${daemon.version}` : 'Loading'}</dd>
        </div>
      </dl>
    </div>
  )
}

const THEMES = ['system', 'dark', 'light'] as const

async function refresh(): Promise<void> {
  try {
    if (canWrite.peek()) await send('POST', '/v1/vendor-data/refresh', {})
  } catch (err) {
    toast({ title: 'The vendors were not read', body: errorText(err), state: 'fail' })
  }
  await reloadLive()
}

export const shellArea: PageArea = {
  routes: [
    { path: '', view: Start, nav: 'home' },
    { path: 'more', view: More, nav: 'more' },
  ],
  nav: [{ id: 'home', to: '', label: 'Home', icon: 'home', section: 'main', order: 10 }],
  commands: [
    {
      id: 'shell.search',
      title: 'Search and commands',
      icon: 'search',
      keys: 'Mod+k /',
      run: () => {
        paletteOpen.value = true
      },
    },
    { id: 'shell.refresh', title: 'Refresh now', icon: 'clock', run: () => void refresh() },
    {
      id: 'shell.theme',
      title: 'Theme',
      icon: 'eye',
      run: () => {
        const next = THEMES[(THEMES.indexOf(theme.peek() || 'system') + 1) % THEMES.length] ?? 'system'
        theme.value = next
        toast({ title: `Theme: ${next}` })
      },
    },
    {
      id: 'shell.help',
      title: 'Help',
      icon: 'note',
      keys: '?',
      run: () => {
        helpOpen.value = true
      },
    },
  ],
}

function sheetElement(): HTMLElement | null {
  return document.querySelector<HTMLElement>('.sheet')
}

export function viewState(): ViewState {
  const box = scrollBox()
  const top = box?.scrollTop ?? 0
  const left = box?.scrollLeft ?? 0
  const fid = document.activeElement?.closest<HTMLElement>('[data-fid]')?.dataset.fid
  return { top, ...(left && { left }), ...(fid && { fid }) }
}

// A new page starts at the top with the focus on its title. Back gives the scroll and the focus back.
function arrive(restore: ViewState | undefined): void {
  const sheet = sheetElement()
  if (!sheet) return
  const title = sheet.querySelector<HTMLElement>('h1')
  if (restore) scrollBox()?.scrollTo(restore.left ?? 0, restore.top)
  // The map keeps its own place: it shows the selected item.
  else for (const box of [sheet, sheet.querySelector('.pane')]) box?.scrollTo(0, 0)
  const before = restore?.fid
    ? sheet.querySelector<HTMLElement>(`[data-fid="${CSS.escape(restore.fid)}"]`)
    : null
  const target = before ?? title
  target?.focus({ preventScroll: true })
  if (!restore && title) announce(title.textContent ?? '')
}

function NotFound() {
  return (
    <div class="pg">
      <PageHead
        title="This page does not exist"
        answer="The address is not correct, or the item is deleted."
        actions={
          <LinkButton to="" kind="main">
            Go to Home
          </LinkButton>
        }
      />
    </div>
  )
}

function Page() {
  const { path, query } = current.value
  const arrived = arrival.value
  const match = registry().match(path)
  const redirect = match && 'redirect' in match.route ? match.route.redirect : undefined
  useLayoutEffect(() => {
    if (arrived) arrive(arrived.restore)
  }, [arrived])
  useEffect(() => {
    if (redirect === undefined) return
    navigate(query.size ? `${redirect}?${query}` : redirect, { replace: true })
  }, [redirect, query])
  if (!match) return <NotFound />
  if (!('view' in match.route)) return null
  const View = match.route.view
  // A new path starts with no error.
  return (
    <Boundary key={path} part={match.route.path.split('/:')[0] || 'home'} page>
      <View params={match.params} query={query} />
    </Boundary>
  )
}

// Up and Down move between the rows of the page.
function rowKeys(e: KeyboardEvent): boolean {
  if ((e.key !== 'ArrowDown' && e.key !== 'ArrowUp') || e.altKey || e.ctrlKey || e.metaKey) return false
  const target = e.target as HTMLElement
  const links = [...(sheetElement()?.querySelectorAll<HTMLElement>('.row .lk, .grid .lk') ?? [])]
  if (e.key === 'ArrowDown' && target.matches('.sheet h1') && links[0]) {
    links[0].focus()
    e.preventDefault()
    return true
  }
  if (!target.matches('.row .lk, .grid .lk')) return false
  listKeys(e, links)
  return true
}

// The keys that scroll a page. A field, a button, a link, a list and an open layer keep their keys.
function scrollKeys(e: KeyboardEvent): boolean {
  if (e.altKey || e.ctrlKey || e.metaKey) return false
  const target = e.target as HTMLElement
  if (target !== document.body && !target.matches('.sheet h1')) return false
  const box = scrollBox()
  if (!box || document.querySelector('dialog[open], [role="menu"]')) return false
  const page = box.clientHeight * 0.9
  const by: Record<string, [number, number]> = {
    ArrowUp: [0, -40],
    ArrowDown: [0, 40],
    ArrowLeft: [-40, 0],
    ArrowRight: [40, 0],
    PageUp: [0, -page],
    PageDown: [0, page],
    ' ': [0, e.shiftKey ? -page : page],
    Home: [0, -box.scrollHeight],
    End: [0, box.scrollHeight],
  }
  const to = by[e.key]
  if (!to) return false
  box.scrollBy(...to)
  e.preventDefault()
  return true
}

function useGlobalKeys(): void {
  useEffect(() => {
    const reader = new KeyReader(isMac())
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || rowKeys(e) || scrollKeys(e)) return
      const hit = reader.read(e, [...pageCommands.peek(), ...registry().commands], {
        editable: isEditable(e.target),
        layer: document.querySelector('dialog[open], [role="menu"]') !== null,
      })
      if (!hit) return
      e.preventDefault()
      if (hit !== 'wait') hit.run()
    }
    addEventListener('keydown', onKey)
    return () => removeEventListener('keydown', onKey)
  }, [])
}

// After a daemon update, offer a reload.
function useUpdateNotice(): void {
  const version = live.version.value
  const seen = useRef<string | undefined>(undefined)
  useEffect(() => {
    if (!version) return
    if (seen.current && seen.current !== version) notices.newVersion(version)
    seen.current = version
  }, [version])
}

function useConnectionNotice(): void {
  const state = connection.value
  const lost = useRef(false)
  useEffect(() => {
    if (state === 'closed' && !lost.current) {
      lost.current = true
      announce('No connection to the daemon')
    } else if (state === 'open' && lost.current) {
      lost.current = false
      announce('Connected to the daemon again')
    }
  }, [state])
}

function Frame() {
  useGlobalKeys()
  useUpdateNotice()
  useConnectionNotice()
  const { path, query } = current.value
  const route = registry().match(path)?.route
  const full = route && 'view' in route && route.fills && query.get('full') === '1'
  return (
    <>
      <div class={full ? 'shell full' : 'shell'}>
        <Boundary part="sidebar">
          <Sidebar />
        </Boundary>
        <main class="sheet">
          <Page />
        </main>
        <Boundary part="tabbar">
          <TabBar />
        </Boundary>
      </div>
      <Boundary part="palette">
        <Palette />
      </Boundary>
      <Help />
      <AskHost />
      <MenuHost />
      <Toasts />
      <div class="sr" aria-live="polite">
        {announcement.value}
      </div>
    </>
  )
}

// A page with no sidebar and no bar.
function Bare() {
  return (
    <>
      <main class="sheet bare">
        <Page />
      </main>
      <div class="sr" aria-live="polite">
        {announcement.value}
      </div>
    </>
  )
}

type Gate =
  | { state: 'wait' | 'open' | 'pair' }
  | { state: 'moved'; home: Home }
  | { state: 'refused' | 'down'; text: string }

// The shell shows only when the daemon gives this browser access.
export function App() {
  const [gate, setGate] = useState<Gate>({ state: 'wait' })
  const check = () => {
    setGate({ state: 'wait' })
    loadSession().then(
      (session) => {
        if (session.stream) live.prime(session.stream)
        live.start()
        setGate({ state: 'open' })
      },
      (err: unknown) => {
        const status = err instanceof ApiError ? err.status : 0
        const home = movedHome(err)
        if (home) setGate({ state: 'moved', home })
        // The client opened the pair page.
        else if (status === 401) setGate({ state: 'pair' })
        else setGate({ state: status === 403 ? 'refused' : 'down', text: errorText(err) })
      },
    )
  }
  useEffect(check, [])
  const route = registry().match(current.value.path)?.route
  const bare = route !== undefined && 'view' in route && route.bare
  if (gate.state === 'pair' || (gate.state === 'open' && bare)) return <Bare />
  if (gate.state === 'open') return <Frame />
  return (
    <main class="gate">
      <div class="pg">
        {gate.state === 'wait' && <p class="empty">Loading</p>}
        {gate.state === 'moved' && (
          <PageHead
            title={`OverSire moved to ${gate.home.name}`}
            answer="A browser pairs again on the new home."
            actions={
              gate.home.url && (
                <a class="btn main" href={gate.home.url}>
                  Open OverSire on {gate.home.name}
                </a>
              )
            }
          />
        )}
        {gate.state === 'refused' && <PageHead title="This browser has no access" answer={gate.text} />}
        {gate.state === 'down' && (
          <PageHead
            title="The daemon does not answer"
            answer={gate.text}
            actions={
              <Button kind="main" onClick={check}>
                Retry
              </Button>
            }
          />
        )}
      </div>
    </main>
  )
}

import { get } from '../api/client'
import { connection } from '../api/live'
import { type Resource, useResource } from '../api/resource'
import type { DaemonInfo } from '../api/wire/daemon'
import { Boundary } from '../ui/Boundary'
import { Icon } from '../ui/Icon'
import { IconButton } from '../ui/IconButton'
import { Link } from '../ui/Link'
import { openMenu } from '../ui/Menu'
import { listKeys } from '../ui/roving'
import { Status, type StatusKind } from '../ui/Status'
import { StatusGlyph } from '../ui/StatusGlyph'
import { paletteOpen } from './Palette'
import { type NavEntry, type NavSection, registry } from './registry'
import { current } from './router'

export function useDaemon(): Resource<DaemonInfo> {
  return useResource('whoami', (signal) => get<DaemonInfo>('/v1/whoami', { signal }), [])
}

const CONNECTION: Record<string, [StatusKind, string]> = {
  open: ['pass', 'Connected'],
  connecting: ['wait', 'Connecting'],
  closed: ['fail', 'No connection'],
}

export function ConnectionMark() {
  const [state, word] = CONNECTION[connection.value] as [StatusKind, string]
  return <Status state={state}>{word}</Status>
}

// The id of the entry of the page that shows: the nav of its route, else the entry with the longest path.
export function currentNav(): string | undefined {
  const path = current.value.path
  const route = registry().match(path)?.route
  if (route && 'view' in route && route.nav) return route.nav
  return registry()
    .nav.value.filter((e) => e.to === path || (e.to !== '' && path.startsWith(`${e.to}/`)))
    .sort((a, b) => b.to.length - a.to.length)[0]?.id
}

export function NavBadge({ entry }: { entry: NavEntry }) {
  return (
    <Boundary part={`badge/${entry.id}`} small>
      <Badge entry={entry} />
    </Boundary>
  )
}

function Badge({ entry }: { entry: NavEntry }) {
  const badge = entry.badge?.value
  if (!badge) return null
  if (!badge.state) {
    return (
      <>
        <span class="count" aria-hidden="true">
          {badge.count}
        </span>
        <span class="sr">{badge.label}</span>
      </>
    )
  }
  return (
    <span class={`st ${badge.state}`} role="img" aria-label={badge.label}>
      <StatusGlyph state={badge.state} />
      <span>{badge.count}</span>
    </span>
  )
}

export function NavMark({ entry }: { entry: NavEntry }) {
  return entry.mark ?? (entry.icon ? <Icon name={entry.icon} /> : null)
}

export function FavMark({ entry }: { entry: NavEntry }) {
  if (!entry.favorite) return null
  return (
    <span class="fav" role="img" aria-label="Favorite">
      <Icon name="star" />
    </span>
  )
}

function NavRow({ entry, here }: { entry: NavEntry; here: boolean }) {
  const { menu } = entry
  return (
    <div class="navrow">
      <Link
        to={entry.to}
        class="nav"
        aria-current={here ? 'page' : undefined}
        onContextMenu={(e) => {
          if (!menu) return
          e.preventDefault()
          // The menu key has no point: the menu opens at the row.
          openMenu(e.button === 2 ? { x: e.clientX, y: e.clientY } : e.currentTarget, menu)
        }}
      >
        <NavMark entry={entry} />
        <span class="cut">{entry.label}</span>
        <FavMark entry={entry} />
        <NavBadge entry={entry} />
      </Link>
      {menu && (
        <IconButton
          small
          icon="more"
          class="navmenu"
          label={`Actions of ${entry.label}`}
          aria-haspopup="menu"
          onClick={(e) => openMenu(e.currentTarget, menu)}
        />
      )}
    </div>
  )
}

export const mark = (
  <svg width="22" height="22" viewBox="0 0 22 22" aria-hidden="true">
    <circle cx="11" cy="11" r="8.6" fill="none" stroke="currentColor" stroke-width="2.4" />
    <circle cx="11" cy="11" r="3.4" fill="currentColor" />
  </svg>
)

export function Sidebar() {
  const nav = registry().nav.value
  const here = currentNav()
  const daemon = useDaemon().data.value
  const newSession = registry().commands.find((c) => c.id === 'session.new')
  const section = (name: NavSection, title?: string) => {
    const rows = nav.filter((e) => e.section === name)
    if (rows.length === 0) return null
    return (
      <>
        {title && <h2>{title}</h2>}
        {rows.map((e) => (
          <NavRow key={e.id} entry={e} here={e.id === here} />
        ))}
      </>
    )
  }
  return (
    <nav
      class="side"
      aria-label="Main"
      onKeyDown={(e) => listKeys(e, [...e.currentTarget.querySelectorAll<HTMLElement>('a, button')])}
    >
      <div class="brand">
        {mark}
        <b class="grow">OverSire</b>
        <IconButton
          small
          icon="search"
          label="Search"
          onClick={() => {
            paletteOpen.value = true
          }}
        />
        {newSession && <IconButton small icon="plus" label="New session" onClick={() => newSession.run()} />}
      </div>
      {section('main')}
      {section('projects', 'Projects')}
      {section('views', 'Views')}
      <div class="grow" />
      {section('foot')}
      <div class="foot">
        <span class="cut">{daemon ? `${daemon.machine} · ${daemon.version}` : 'Daemon'}</span>
        <ConnectionMark />
      </div>
    </nav>
  )
}

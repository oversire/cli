import { computed, type ReadonlySignal, signal } from '@preact/signals'
import type { FunctionComponent, VNode } from 'preact'
import { useEffect } from 'preact/hooks'
import type { IconName } from '../ui/Icon'
import type { StatusKind } from '../ui/Status'
import { type Match, matchRoute, shape } from './router'

export type RouteProps = { params: Record<string, string>; query: URLSearchParams }
export type Route =
  | {
      path: string
      view: FunctionComponent<RouteProps>
      nav?: string // id of the current entry
      bare?: boolean // no sidebar and no bar
      fills?: boolean // ?full=1 hides the sidebar and the bar
    }
  | { path: string; redirect: string }
export type MenuItem =
  | { label: string; icon?: IconName; keys?: string; disabled?: boolean; risk?: boolean; run(): void }
  | 'separator'
export type Badge = { count: number; state?: StatusKind; label: string } // label: "2 need you"
export type NavSection = 'main' | 'projects' | 'views' | 'foot'
export type NavEntry = {
  id: string
  to: string
  label: string
  icon?: IconName
  mark?: VNode
  favorite?: boolean
  menu?: MenuItem[]
  section: NavSection
  order: number
  badge?: ReadonlySignal<Badge | undefined>
}
export type Slot = 'work' | 'item' | 'epic' | 'project'
export type SlotTab = {
  slot: Slot
  id: string
  label: string
  order: number
  view: FunctionComponent<RouteProps>
  ownPane?: boolean // the tab draws its filter row and its own pane
}
export type Command = { id: string; title: string; icon?: IconName; keys?: string; run(): void }
export type PaletteItem = {
  id: string
  title: string
  key?: string
  icon?: IconName
  to: string
  state?: string // a word that shows in the row
  words?: string // more text that the search reads
}
// `items` gives the whole list one time, and the palette filters it. `find` searches for the typed words.
export type PaletteSource = { group: string } & (
  | { items(signal: AbortSignal): Promise<PaletteItem[]> }
  | { find(query: string, signal: AbortSignal): Promise<PaletteItem[]> }
)
export type PageArea = {
  routes?: Route[]
  tabs?: SlotTab[]
  nav?: NavEntry[] | ReadonlySignal<NavEntry[]>
  commands?: Command[]
  sources?: PaletteSource[]
}

const entries = (nav: PageArea['nav']): NavEntry[] => (!nav ? [] : Array.isArray(nav) ? nav : nav.value)

// Registry joins the areas. A route or a nav entry of an area replaces the same one of the shell.
export class Registry {
  readonly routes: Route[]
  readonly commands: Command[]
  readonly sources: PaletteSource[]
  readonly nav: ReadonlySignal<NavEntry[]>
  private readonly tabs: SlotTab[]

  constructor(areas: PageArea[], shell: PageArea = {}) {
    const own = areas.flatMap((a) => a.routes ?? [])
    const shapes = new Set<string>()
    for (const r of own) {
      if (shapes.has(shape(r.path))) throw new Error(`Two routes have the pattern "${r.path}".`)
      shapes.add(shape(r.path))
    }
    this.routes = [...own, ...(shell.routes ?? []).filter((r) => !shapes.has(shape(r.path)))]
    this.commands = [...(shell.commands ?? []), ...areas.flatMap((a) => a.commands ?? [])]
    this.sources = areas.flatMap((a) => a.sources ?? [])
    this.tabs = areas.flatMap((a) => a.tabs ?? []).sort((a, b) => a.order - b.order)
    this.nav = computed(() => {
      const list = areas.flatMap((a) => entries(a.nav))
      const rest = entries(shell.nav).filter((s) => !list.some((e) => e.id === s.id))
      return [...list, ...rest].sort((a, b) => a.order - b.order)
    })
  }

  match(path: string): Match<Route> | undefined {
    return matchRoute(this.routes, path)
  }

  slotTabs(slot: Slot): SlotTab[] {
    return this.tabs.filter((t) => t.slot === slot)
  }

  // Tells if a page or a tab of this path exists. "work/review" needs more than "work/:tab?".
  has(path: string): boolean {
    const [head, tab] = path.split('/')
    if (tab === undefined) return this.routes.some((r) => r.path.split('/')[0] === head)
    return (
      this.tabs.some((t) => t.slot === head && t.id === tab) ||
      this.routes.some((r) => r.path === path || r.path.startsWith(`${path}/`))
    )
  }
}

let shown = new Registry([])

export function register(areas: PageArea[], shell: PageArea): Registry {
  shown = new Registry(areas, shell)
  return shown
}

export function registry(): Registry {
  return shown
}

export function slotTabs(slot: Slot): SlotTab[] {
  return shown.slotTabs(slot)
}

const mounted = signal<Command[][]>([])
// Two views with the same command give one. The last one that mounted wins.
export const pageCommands: ReadonlySignal<Command[]> = computed(() => [
  ...new Map(mounted.value.flat().map((c) => [c.id, c])).values(),
])

// The keys work while the view is mounted. The palette shows these commands first.
export function useKeys(commands: Command[]): void {
  useEffect(() => {
    mounted.value = [...mounted.peek(), commands]
    return () => {
      mounted.value = mounted.peek().filter((c) => c !== commands)
    }
  }, [commands])
}

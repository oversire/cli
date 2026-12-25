import { Boundary } from '../ui/Boundary'
import { Icon, type IconName } from '../ui/Icon'
import { Link } from '../ui/Link'
import { StatusGlyph } from '../ui/StatusGlyph'
import { type NavEntry, registry } from './registry'
import { current } from './router'
import { currentNav } from './Sidebar'

// The bar of the phone. An entry shows only when its page exists.
const BAR: { id: string; to: string; label: string; icon: IconName }[] = [
  { id: 'home', to: '', label: 'Home', icon: 'home' },
  { id: 'work', to: 'work', label: 'Work', icon: 'work' },
  { id: 'runs', to: 'runs', label: 'Runs', icon: 'runs' },
  { id: 'review', to: 'work/review', label: 'Review', icon: 'merge' },
  { id: 'more', to: 'more', label: 'More', icon: 'menu' },
]

function here(): string {
  if (/^work\/review(\/|$)/.test(current.value.path)) return 'review'
  const id = currentNav()
  return id === 'home' || id === 'work' || id === 'runs' ? id : 'more'
}

function BarBadge({ entry }: { entry: NavEntry }) {
  const badge = entry.badge?.value
  return badge?.state ? <StatusGlyph state={badge.state} label={badge.label} /> : null
}

export function TabBar() {
  const nav = registry().nav.value
  const on = here()
  return (
    <nav class="tabbar" aria-label="Bar">
      {BAR.filter((b) => b.to === 'more' || registry().has(b.to)).map((b) => {
        const entry = nav.find((e) => e.id === b.id)
        return (
          <Link key={b.id} to={b.to} aria-current={b.id === on ? 'page' : undefined}>
            <Icon name={b.icon} />
            {b.label}
            {entry && (
              <Boundary part={`badge/${entry.id}`} small>
                <BarBadge entry={entry} />
              </Boundary>
            )}
          </Link>
        )
      })}
    </nav>
  )
}

import { useLayoutEffect } from 'preact/hooks'
import { current } from '../shell/router'
import { setTitle } from '../shell/title'
import { Link } from './Link'
import { tabListKeys } from './roving'
import { STATE_WORDS, StatusGlyph, type StatusKind } from './StatusGlyph'

type Tab = { to: string; label: string; count?: number; state?: StatusKind }

// Tabs that are links. One Tab stop: Left, Right, Home and End move.
export function NavTabs({ label, tabs }: { label: string; tabs: Tab[] }) {
  const { path, query } = current.value
  const full = `${path}?${query}`
  const here = tabs.find((t) => t.to === full) ?? tabs.find((t) => t.to === path)
  const stop = here ?? tabs[0]
  // The first tab is the page itself, so it adds no view to the title.
  const view = here && here !== tabs[0] ? here.label : ''
  useLayoutEffect(() => {
    setTitle({ view })
    return () => setTitle({ view: '' })
  }, [view])
  return (
    <nav class="tabs" aria-label={label} onKeyDown={tabListKeys}>
      {tabs.map((t) => (
        <Link
          key={t.to}
          to={t.to}
          class="tab"
          data-fid={`tab:${t.to}`}
          tabIndex={t === stop ? 0 : -1}
          aria-current={t === here ? 'page' : undefined}
        >
          {t.state && <StatusGlyph state={t.state} label={STATE_WORDS[t.state]} />}
          {t.label}
          {t.count !== undefined && <span class="count">{t.count}</span>}
        </Link>
      ))}
    </nav>
  )
}

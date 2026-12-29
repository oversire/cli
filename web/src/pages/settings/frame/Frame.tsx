import type { ComponentChildren } from 'preact'
import { useLayoutEffect, useRef } from 'preact/hooks'
import { session } from '../../../api/session'
import { Link } from '../../../ui/Link'
import { PageHead } from '../../../ui/PageHead'
import { Pane } from '../../../ui/Pane'
import { listKeys, tabListKeys } from '../../../ui/roving'
import { PAGES, type Page } from './pages'

// The frame of each settings page: the list of the pages, then the page. The list is a row on a phone.
export function Frame({ page, children }: { page: Page; children: ComponentChildren }) {
  const list = useRef<HTMLElement>(null)
  useLayoutEffect(() => {
    const row = list.current
    const here = row?.querySelector<HTMLElement>('[aria-current]')
    if (row && here) row.scrollLeft = here.offsetLeft - row.offsetLeft - 60
  }, [])
  return (
    <div class="pg set fix">
      <div class="stg">
        <nav
          ref={list}
          class="snv"
          aria-label="Settings"
          onKeyDown={(e) => {
            listKeys(e, [...e.currentTarget.querySelectorAll<HTMLElement>('a')])
            tabListKeys(e)
          }}
        >
          {PAGES.map((p) => (
            <Link
              key={p.id}
              to={`settings/${p.id}`}
              class="nav"
              data-fid={`set:${p.id}`}
              tabIndex={p === page ? 0 : -1}
              aria-current={p === page ? 'page' : undefined}
            >
              <span class="cut">{p.title}</span>
            </Link>
          ))}
        </nav>
        <div class="setc">
          <PageHead
            title={page.title}
            answer={page.answer.replace('{machine}', session.value?.machine ?? 'this machine')}
          />
          <Pane>{children}</Pane>
        </div>
      </div>
    </div>
  )
}

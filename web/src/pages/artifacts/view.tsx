import { useEffect, useMemo, useRef, useState } from 'preact/hooks'
import { get } from '../../api/client'
import { useResource } from '../../api/resource'
import type { ArtifactDetail } from '../../api/wire/artifact'
import { type Command, type RouteProps, useKeys } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { IconButton } from '../../ui/IconButton'
import { Loaded } from '../../ui/Loaded'
import { PageHead } from '../../ui/PageHead'
import { type Panel, RowMenu, RowPanel } from './menu'
import './artifacts.css'

const showSidebar = () => setQuery({ full: undefined })

const versionOf = (path: string) => /\/v\/(\d+)$/.exec(path)?.[1]

// In these states the artifact page does its own work with Esc.
const usesEsc = (page: Window) =>
  page.document.querySelector('dialog[open], #comment[aria-pressed="true"], #updated:not([hidden])') !==
    null || new URLSearchParams(page.location.search).has('board')

// The error page of the browser (no connection) has another origin and gives nothing.
const pageOf = (frame: HTMLIFrameElement | null) => frame?.contentDocument?.defaultView

type FrameProps = { link: string; title: string; version: string | undefined }

// The page of the artifact. A change of the row does not load it again.
function ArtifactFrame({ link, title, version }: FrameProps) {
  const ref = useRef<HTMLIFrameElement>(null)
  const srcOf = (v?: string) => new URL(link).pathname + (v ? `/v/${v}` : '')
  const [src] = useState(() => srcOf(version))

  // A link of the app to another version loads it.
  useEffect(() => {
    const at = pageOf(ref.current)?.location
    if (at?.pathname.startsWith('/artifacts/') && versionOf(at.pathname) !== version)
      at.replace(srcOf(version))
  }, [version])

  const loaded = () => {
    const page = pageOf(ref.current)
    if (!page) return
    setQuery({ v: versionOf(page.location.pathname) })
    // The capture listener reads the state before the artifact page changes it.
    let used = false
    page.addEventListener(
      'keydown',
      () => {
        used = usesEsc(page)
      },
      true,
    )
    page.addEventListener('keydown', (e) => {
      if (e.key === 'Escape' && !used && !e.defaultPrevented) showSidebar()
    })
  }

  return <iframe ref={ref} class="art-frame" title={title} src={src} onLoad={loaded} />
}

// An artifact of this machine in the app.
export function ArtifactView({ params, query }: RouteProps) {
  const id = params.id ?? ''
  const r = useResource(
    `artifact-view:${id}`,
    (signal) => get<ArtifactDetail>(`/v1/artifacts/${encodeURIComponent(id)}`, { signal }),
    ['kind/artifact.*', 'state/artifacts'],
  )
  const [panel, setPanel] = useState<Panel>()
  const row = r.data.value?.artifact
  const full = query.get('full') === '1'
  const version = /^\d+$/.exec(query.get('v') ?? '')?.[0]
  const shown = version ?? (row?.latest || undefined)
  const reload = () => r.reload()
  const commands = useMemo<Command[]>(
    () =>
      full ? [{ id: 'artifact.sidebar', title: 'Show the sidebar', keys: 'Escape', run: showSidebar }] : [],
    [full],
  )
  useKeys(commands)

  return (
    <div class="art-view">
      <PageHead
        title={row ? row.title || row.name : 'Artifact'}
        crumb={[{ to: 'artifacts', label: 'Artifacts' }]}
        mark={shown && <span class="count">v{shown}</span>}
        actions={
          row && (
            <>
              <IconButton
                small
                icon="out"
                label="Open in the browser"
                onClick={() => window.open(new URL(row.local).pathname, '_blank', 'noopener')}
              />
              <RowMenu row={row} reload={reload} show={setPanel} />
              <IconButton
                small
                icon={full ? 'min' : 'max'}
                label={full ? 'Show the sidebar' : 'Maximize'}
                aria-pressed={full}
                onClick={() => setQuery({ full: full ? undefined : '1' })}
              />
            </>
          )
        }
      />
      <Loaded of={r}>
        {(d) => (
          <ArtifactFrame
            link={d.artifact.local}
            title={d.artifact.title || d.artifact.name}
            version={version}
          />
        )}
      </Loaded>
      {row && panel && <RowPanel row={row} panel={panel} reload={reload} close={() => setPanel(undefined)} />}
    </div>
  )
}

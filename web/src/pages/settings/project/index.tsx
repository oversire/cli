// The tab "Settings" of a project. The section is the path part "sub".
import { useLayoutEffect, useRef } from 'preact/hooks'
import { useResource } from '../../../api/resource'
import type { ProjectTrackerSettings } from '../../../api/wire/project-look'
import type { ProjectList } from '../../../api/wire/work'
import type { RouteProps } from '../../../shell/registry'
import { Link } from '../../../ui/Link'
import { Pane } from '../../../ui/Pane'
import { listKeys, tabListKeys } from '../../../ui/roving'
import { SettingsBody, useSettings } from '../frame/useSettings'
import { Appearance } from './appearance'
import { readAction, useProjectRead } from './data'
import { Links } from './links'
import { Memory } from './memory'
import {
  isTracker,
  LOCAL_SECTIONS,
  type ProjectsValue,
  projectValues,
  SECTION_TITLES,
  type SectionId,
  sectionOf,
  trackerSections,
} from './model'
import type { SectionProps } from './parts'
import { Epics, Notifications, Review } from './review'
import { Tests } from './tests'
import { Tracker } from './tracker'
import { Work } from './work'
import './project.css'

type Vendors = { vendors: { provider: string; name: string }[] }

const VIEWS = {
  links: Links,
  memory: Memory,
  sessions: Work,
  review: Review,
  epics: Epics,
  tests: Tests,
  notifications: Notifications,
}

function SectionNav({
  project,
  current,
  groups,
}: {
  project: string
  current: SectionId
  groups: [title: string, sections: readonly SectionId[]][]
}) {
  const list = useRef<HTMLElement>(null)
  // On a phone the list is a row: the current section scrolls into view.
  useLayoutEffect(() => {
    const row = list.current
    const here = row?.querySelector<HTMLElement>('[aria-current]')
    if (row && here) row.scrollLeft = here.offsetLeft - row.offsetLeft - 60
  }, [])
  return (
    <nav
      ref={list}
      class="snv"
      aria-label="Project settings"
      onKeyDown={(e) => {
        listKeys(e, [...e.currentTarget.querySelectorAll<HTMLElement>('a')])
        tabListKeys(e)
      }}
    >
      {groups.map(([title, sections]) => (
        <div key={title} class="pset-group">
          <span class="pset-label" id={`pset-nav-${sections[0]}`}>
            {title}
          </span>
          {sections.map((s) => (
            <Link
              key={s}
              to={`project/${project.toLowerCase()}/settings/${s}`}
              class="nav"
              data-fid={`pset:${s}`}
              tabIndex={s === current ? 0 : -1}
              aria-current={s === current ? 'page' : undefined}
            >
              <span class="cut">{SECTION_TITLES[s]}</span>
            </Link>
          ))}
        </div>
      ))}
    </nav>
  )
}

export function ProjectSettings({ params }: RouteProps) {
  const project = (params.key ?? '').toUpperCase()
  const section = sectionOf(params.sub)
  const { book, set } = useSettings('projects')
  const rows = useResource('pset-projects', (signal) => readAction<ProjectList>('project.list', {}, signal), [
    'state/feed',
    'state/store',
  ])
  const settings = useProjectRead<ProjectTrackerSettings>('project.trackerSettings', project)
  const vendors = useResource(
    'pset-vendors',
    (signal) => readAction<Vendors>('vendor.catalog', {}, signal),
    [],
  )
  const row = rows.data.value?.projects.find((p) => p.identifier === project)
  const tracker = vendors.data.value?.vendors.find((v) => v.provider === row?.vendor)?.name ?? 'the tracker'
  return (
    <SettingsBody of={book} page="projects">
      {({ value }) => {
        const all = value as ProjectsValue
        const local = all.settings?.[project] ?? {}
        const shared: SectionProps = {
          project,
          row,
          tracker,
          value: all,
          local,
          set: (path, v) => set(projectValues(all, project, path, v)),
        }
        return (
          <div class="stg pset">
            <SectionNav
              project={project}
              current={section}
              groups={[
                ['In OverSire', LOCAL_SECTIONS],
                [`In ${tracker}`, trackerSections(settings.data.value)],
              ]}
            />
            <div class="setc">
              <h2>{SECTION_TITLES[section]}</h2>
              <Pane>
                {isTracker(section) ? (
                  <Tracker key={project} {...shared} section={section} settings={settings} />
                ) : (
                  <Local
                    key={`${project}:${section}`}
                    {...shared}
                    section={section}
                    settings={settings.data.value}
                  />
                )}
              </Pane>
            </div>
          </div>
        )
      }}
    </SettingsBody>
  )
}

function Local({
  section,
  settings,
  ...props
}: SectionProps & { section: SectionId; settings: ProjectTrackerSettings | undefined }) {
  if (section === 'appearance') return <Appearance {...props} settings={settings} />
  const View = VIEWS[section as keyof typeof VIEWS]
  return <View {...props} />
}

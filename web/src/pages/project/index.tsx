// The project page: the head, the tabs of the slot "project" and the tab of the path.
import { useEffect } from 'preact/hooks'
import { type PageArea, type RouteProps, slotTabs } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { Boundary } from '../../ui/Boundary'
import { NavTabs } from '../../ui/NavTabs'
import { TabView } from '../../ui/Pane'
import { closed } from '../work-kit/epics'
import { Board } from './board'
import { useEpics, useProjects } from './data'
import { ProjectEpics } from './epics'
import { Head } from './head'
import { Items } from './items'
import { openTab } from './model'
import { nav } from './nav'
import { Summary } from './summary'
import './project.css'

function ProjectPage(props: RouteProps) {
  const { key = '', tab = '' } = props.params
  const project = key.toUpperCase()
  const all = useProjects().data.value?.projects
  const row = all?.find((p) => p.identifier === project)
  const untracked = all !== undefined && !row
  const epics = useEpics(project).data.value
  const counts: Record<string, number | undefined> = {
    epics: epics?.filter((e) => !closed(e)).length,
    items: row?.open,
  }
  const tabs = slotTabs('project')
  const moved = openTab(tab, props.query)
  const shown = moved ? undefined : (tabs.find((t) => t.id === tab) ?? tabs[0])
  const base = `project/${key}`
  useEffect(() => {
    if (moved) navigate(`${base}/${moved}`, { replace: true })
  }, [moved, base])
  return (
    <div class="pg fix">
      <Head projectKey={project} summary={shown?.id === 'summary'} />
      {!untracked && (
        <>
          <NavTabs
            label="Project"
            tabs={tabs.map((t, i) => ({
              to: i === 0 && !tab ? base : `${base}/${t.id}`,
              label: t.label,
              ...(counts[t.id] !== undefined && { count: counts[t.id] as number }),
            }))}
          />
          {shown && (
            <Boundary part={`project/${shown.id}`}>
              <TabView tab={shown} {...props} />
            </Boundary>
          )}
        </>
      )}
    </div>
  )
}

export const area: PageArea = {
  routes: [{ path: 'project/:key/:tab?/:sub?', view: ProjectPage }],
  nav,
  tabs: [
    { slot: 'project', id: 'summary', label: 'Summary', order: 10, view: Summary },
    { slot: 'project', id: 'epics', label: 'Epics', order: 20, view: ProjectEpics, ownPane: true },
    { slot: 'project', id: 'items', label: 'Items', order: 30, view: Items, ownPane: true },
    { slot: 'project', id: 'board', label: 'Board', order: 40, view: Board },
  ],
}

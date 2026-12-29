// The project page: the head, the tabs of the slot "project" and the tab of the path.
import { type PageArea, type RouteProps, slotTabs } from '../../shell/registry'
import { Boundary } from '../../ui/Boundary'
import { NavTabs } from '../../ui/NavTabs'
import { TabView } from '../../ui/Pane'
import { Board } from './board'
import { useProjects } from './data'
import { Head } from './head'
import { List } from './list'
import { nav } from './nav'
import { Summary } from './summary'
import './project.css'

function ProjectPage(props: RouteProps) {
  const { key = '', tab } = props.params
  const project = key.toUpperCase()
  const all = useProjects().data.value?.projects
  const untracked = all !== undefined && !all.some((p) => p.identifier === project)
  const tabs = slotTabs('project')
  const shown = tabs.find((t) => t.id === tab) ?? tabs[0]
  const base = `project/${key}`
  return (
    <div class="pg fix">
      <Head projectKey={project} summary={shown?.id === 'summary'} />
      {!untracked && (
        <>
          <NavTabs
            label="Project"
            tabs={tabs.map((t, i) => ({ to: i === 0 && !tab ? base : `${base}/${t.id}`, label: t.label }))}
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
    { slot: 'project', id: 'list', label: 'List', order: 50, view: List, ownPane: true },
    { slot: 'project', id: 'board', label: 'Board', order: 60, view: Board },
  ],
}

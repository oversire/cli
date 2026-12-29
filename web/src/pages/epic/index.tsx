// The epic page: the head, the tabs of the slot "epic" and the tab of the path.
import type { FunctionComponent } from 'preact'
import { type PageArea, type RouteProps, slotTabs } from '../../shell/registry'
import { Boundary } from '../../ui/Boundary'
import { NavTabs } from '../../ui/NavTabs'
import { epicList } from '../work-kit/reads'
import { Changes } from './changes'
import { Head } from './head'
import { Items, Steps } from './members'
import { Time, Timeline, Usage } from './numbers'
import { Overview } from './overview'
import './epic.css'

function EpicPage(props: RouteProps) {
  const { project = '', id = '', tab } = props.params
  const tabs = slotTabs('epic')
  const shown = tabs.find((t) => t.id === tab) ?? tabs[0]
  const base = `epic/${project}/${id}`
  return (
    <div class="pg">
      <Head params={props.params} />
      <NavTabs
        label="Epic"
        tabs={tabs.map((t, i) => ({ to: i === 0 && !tab ? base : `${base}/${t.id}`, label: t.label }))}
      />
      {shown && (
        <Boundary part={`epic/${shown.id}`}>
          <shown.view {...props} />
        </Boundary>
      )}
    </div>
  )
}

const tab = (id: string, label: string, order: number, view: FunctionComponent<RouteProps>) => ({
  slot: 'epic' as const,
  id,
  label,
  order,
  view,
})

export const area: PageArea = {
  routes: [{ path: 'epic/:project/:id/:tab?', view: EpicPage }],
  tabs: [
    tab('overview', 'Overview', 10, Overview),
    tab('steps', 'Steps', 20, Steps),
    tab('items', 'Items', 30, Items),
    tab('changes', 'Changes', 40, Changes),
    tab('usage', 'Usage', 50, Usage),
    tab('time', 'Time', 60, Time),
    tab('timeline', 'Timeline', 70, Timeline),
  ],
  sources: [
    {
      group: 'Epics',
      items: async (signal) =>
        (await epicList({}, signal)).map((e) => ({
          id: `${e.project}:${e.id}`,
          title: `${e.title} · ${e.project}`,
          key: e.shortId,
          icon: 'work' as const,
          state: e.state,
          to: `epic/${encodeURIComponent(e.project)}/${encodeURIComponent(e.id)}`,
        })),
    },
  ],
}

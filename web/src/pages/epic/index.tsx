// The epic page: the head, the tabs of the slot "epic" and the tab of the path.
import type { FunctionComponent } from 'preact'
import { type PageArea, type RouteProps, slotTabs } from '../../shell/registry'
import { Boundary } from '../../ui/Boundary'
import { NavTabs } from '../../ui/NavTabs'
import { TabView } from '../../ui/Pane'
import { epicList, useEpic } from '../work-kit/reads'
import { Changes, useChangeReads } from './changes'
import { Head } from './head'
import { Items, Steps } from './members'
import { changes } from './model'
import { Overview } from './overview'
import { Time } from './time'
import { Timeline } from './timeline'
import { Usage } from './usage'
import './epic.css'

function EpicPage(props: RouteProps) {
  const { project = '', id = '', tab } = props.params
  const tabs = slotTabs('epic')
  const shown = tabs.find((t) => t.id === tab) ?? tabs[0]
  const base = `epic/${project}/${id}`
  const epic = useEpic(props.params).data.value
  const { reviews, pulls } = useChangeReads(epic)
  const page = reviews.data.value
  const counts: Record<string, number | undefined> = {
    items: epic?.members.length,
    changes: epic && page && changes(epic.members, page.reviews, pulls.data.value?.prs ?? [], true).length,
  }
  return (
    <div class="pg fix">
      <Head params={props.params} />
      <NavTabs
        label="Epic"
        tabs={tabs.map((t, i) => {
          const count = counts[t.id]
          return {
            to: i === 0 && !tab ? base : `${base}/${t.id}`,
            label: t.label,
            ...(count !== undefined && { count }),
          }
        })}
      />
      {shown && (
        <Boundary part={`epic/${shown.id}`}>
          <TabView tab={shown} {...props} />
        </Boundary>
      )}
    </div>
  )
}

const tab = (
  id: string,
  label: string,
  order: number,
  view: FunctionComponent<RouteProps>,
  ownPane = false,
) => ({ slot: 'epic' as const, id, label, order, view, ownPane })

export const area: PageArea = {
  routes: [{ path: 'epic/:project/:id/:tab?', view: EpicPage }],
  tabs: [
    tab('overview', 'Overview', 10, Overview),
    tab('steps', 'Steps', 20, Steps),
    tab('items', 'Items', 30, Items, true),
    tab('changes', 'Changes', 40, Changes, true),
    tab('usage', 'Usage', 50, Usage, true),
    tab('time', 'Time', 60, Time, true),
    tab('timeline', 'Timeline', 70, Timeline, true),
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

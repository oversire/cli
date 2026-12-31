// The item page: item/:key/:tab?. It owns the slot "item".
import { type PageArea, type RouteProps, type SlotTab, slotTabs } from '../../shell/registry'
import { Boundary } from '../../ui/Boundary'
import { Loaded } from '../../ui/Loaded'
import { NavTabs } from '../../ui/NavTabs'
import { Pane } from '../../ui/Pane'
import { useItem } from './data'
import { Head } from './head'
import { OverviewTab } from './overview'
import { PlanTab } from './plan'
import { RunbookTab } from './runbook'
import { SubItemsTab } from './subitems'
import { TimeTab } from './time'
import { TimelineTab } from './timeline'
import { UsageTab } from './usage'
import './item.css'

function ItemPage({ params, query }: RouteProps) {
  const key = (params.key ?? '').toUpperCase()
  const read = useItem(key)
  const item = read.data.value
  // The other tabs have writes, and their reads do not give a deleted ticket.
  const tabs = slotTabs('item').filter((t) => !item?.deleted || t.id === 'overview')
  const shown = tabs.find((t) => t.id === params.tab) ?? tabs[0]
  return (
    <div class="pg fix it-page">
      <div class="it-head">
        <Head itemKey={key} {...(item ? { item } : {})} changed={() => void read.reload()} />
      </div>
      <NavTabs
        label="Parts of the item"
        tabs={tabs.map((t) => ({
          to: t.id === 'overview' ? `item/${key}` : `item/${key}/${t.id}`,
          label: t.label,
          ...(t.id === 'subitems' && item?.subTotal ? { count: item.subTotal } : {}),
        }))}
      />
      <Pane>
        <Loaded of={read}>
          {() =>
            shown ? (
              <Boundary part={`item/${shown.id}`}>
                <shown.view params={{ ...params, key }} query={query} />
              </Boundary>
            ) : (
              <p />
            )
          }
        </Loaded>
      </Pane>
    </div>
  )
}

const tab = (id: string, label: string, order: number, view: SlotTab['view']): SlotTab => ({
  slot: 'item',
  id,
  label,
  order,
  view,
})

export const area: PageArea = {
  routes: [{ path: 'item/:key/:tab?', view: ItemPage, nav: 'work', fills: true }],
  tabs: [
    tab('overview', 'Overview', 0, OverviewTab),
    tab('plan', 'Plan', 10, PlanTab),
    tab('subitems', 'Sub-items', 30, SubItemsTab),
    tab('runbook', 'Runbook', 40, RunbookTab),
    tab('usage', 'Usage', 50, UsageTab),
    tab('time', 'Time', 60, TimeTab),
    tab('activity', 'Timeline', 70, TimelineTab),
  ],
}

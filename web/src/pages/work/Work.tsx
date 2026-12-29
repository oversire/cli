import { canWrite } from '../../api/session'
import { type RouteProps, slotTabs } from '../../shell/registry'
import { navigate, setQuery } from '../../shell/router'
import { Boundary } from '../../ui/Boundary'
import { Button } from '../../ui/Button'
import { NavTabs } from '../../ui/NavTabs'
import { PageHead } from '../../ui/PageHead'
import { TabView } from '../../ui/Pane'
import { NewEpic } from '../work-kit/NewEpic'
import { NewItem, type NewItemValues } from '../work-kit/NewItem'
import { useItems } from '../work-kit/reads'
import { useQueue } from './data'
import './work.css'

// The values of the dialog that the URL holds.
function values(query: URLSearchParams): NewItemValues {
  const out: NewItemValues = {}
  for (const name of ['project', 'title', 'goal', 'text'] as const) {
    const value = query.get(name)
    if (value) out[name] = value
  }
  return out
}

export function Work(props: RouteProps) {
  const { params, query } = props
  const tabs = slotTabs('work')
  const tab = tabs.find((t) => t.id === params.tab) ?? tabs[0]
  const epics = tab?.id === 'epics'
  const items = useItems(tab?.id === 'items' && query.get('mine') === '1')
  const queue = useQueue()
  const open = items.data.value?.open
  const lanes = queue.data.value?.lanes
  const answer = [
    open !== undefined && `${open} open items.`,
    lanes &&
      `${lanes.reduce((n, l) => n + l.running.length, 0)} of ${lanes.reduce((n, l) => n + l.slots, 0)} agent slots are in use.`,
  ]
    .filter(Boolean)
    .join(' ')
  const dialog = canWrite.value ? query.get('new') : null
  // `project` is also the filter of the epics.
  const close = () =>
    setQuery({ new: undefined, title: undefined, goal: undefined, ...(!epics && { project: undefined }) })
  return (
    <div class="pg fix">
      <PageHead
        title="Work"
        answer={answer || undefined}
        actions={
          canWrite.value && (
            <Button kind="main" icon="plus" onClick={() => setQuery({ new: epics ? 'epic' : 'item' })}>
              {epics ? 'New epic' : 'New item'}
            </Button>
          )
        }
      />
      <NavTabs label="Work" tabs={tabs.map((t) => ({ to: `work/${t.id}`, label: t.label }))} />
      {tab && (
        <Boundary part={`work/${tab.id}`}>
          <TabView tab={tab} {...props} />
        </Boundary>
      )}
      {dialog === 'item' && (
        <NewItem initial={values(query)} onClose={close} made={(key) => navigate(`item/${key}`)} />
      )}
      {dialog === 'epic' && (
        <NewEpic
          project={query.get('project') ?? ''}
          onClose={close}
          made={(project, id) => navigate(`epic/${project}/${id}`)}
        />
      )}
    </div>
  )
}

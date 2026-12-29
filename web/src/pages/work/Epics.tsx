// The Epics tab of Work: the epics of all projects.
import { useResource } from '../../api/resource'
import type { RouteProps } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { Loaded } from '../../ui/Loaded'
import { Pane } from '../../ui/Pane'
import { Select } from '../../ui/Select'
import { Switch } from '../../ui/Switch'
import { EpicRows } from '../work-kit/EpicRows'
import { shownEpics } from '../work-kit/epics'
import { epicList } from '../work-kit/reads'

export function EpicsTab({ query }: RouteProps) {
  const filter = {
    project: query.get('project') ?? '',
    mine: query.get('mine') === '1',
    done: query.get('done') === '1',
  }
  const epics = useResource('work.epics', (signal) => epicList({}, signal), [
    'state/feed',
    'state/sessions',
    'state/store',
  ])
  const projects = [...new Set((epics.data.value ?? []).map((e) => e.project))].sort()
  return (
    <>
      <div class="tools">
        <Select
          aria-label="Project"
          value={filter.project}
          onChange={(e) => setQuery({ project: e.currentTarget.value || undefined })}
          options={[{ value: '', label: 'All projects' }, ...projects.map((p) => ({ value: p, label: p }))]}
        />
        <Switch
          label="Mine"
          checked={filter.mine}
          onChange={(on) => setQuery({ mine: on ? '1' : undefined })}
        />
        <Switch
          label="Show done"
          checked={filter.done}
          onChange={(on) => setQuery({ done: on ? '1' : undefined })}
        />
      </div>
      <Pane>
        <Loaded of={epics}>
          {(data) => <EpicRows epics={shownEpics(data, filter)} changed={() => void epics.reload()} />}
        </Loaded>
      </Pane>
    </>
  )
}

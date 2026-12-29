// The tab "Epics" of a project. The text and the done switch are in the URL.
import { hasWords } from '../../shell/keys'
import type { RouteProps } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { Loaded } from '../../ui/Loaded'
import { Pane } from '../../ui/Pane'
import { Switch } from '../../ui/Switch'
import { TextInput } from '../../ui/TextInput'
import { EpicRows } from '../work-kit/EpicRows'
import { closed, shownEpics } from '../work-kit/epics'
import { useEpics } from './data'

export function ProjectEpics({ params, query }: RouteProps) {
  const project = (params.key ?? '').toUpperCase()
  const epics = useEpics(project)
  const text = query.get('q') ?? ''
  const done = query.get('done') === '1'
  const count = epics.data.value?.filter(closed).length
  return (
    <>
      <div class="tools">
        <TextInput
          type="search"
          aria-label="Filter the epics"
          placeholder="Filter the epics"
          value={text}
          onInput={(e) => setQuery({ q: e.currentTarget.value || undefined })}
        />
        <Switch
          label="Show done"
          {...(count !== undefined && { count })}
          checked={done}
          onChange={(on) => setQuery({ done: on ? '1' : undefined })}
        />
      </div>
      <Pane>
        <Loaded of={epics}>
          {(list) => (
            <EpicRows
              project={project}
              epics={shownEpics(list, { project, mine: false, done }).filter((e) =>
                hasWords(text, e.shortId, e.title),
              )}
              changed={() => void epics.reload()}
            />
          )}
        </Loaded>
      </Pane>
    </>
  )
}

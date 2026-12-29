// The tab "Epics" of a project. The text and the done switch are in the URL.
import { canWrite } from '../../api/session'
import type { EpicRow } from '../../api/wire/work'
import { hasWords } from '../../shell/keys'
import type { RouteProps } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { Button } from '../../ui/Button'
import { Loaded } from '../../ui/Loaded'
import { Pane } from '../../ui/Pane'
import { Section } from '../../ui/Section'
import { Switch } from '../../ui/Switch'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { EpicRows } from '../work-kit/EpicRows'
import { closed, openAfterClose, shownEpics } from '../work-kit/epics'
import { io } from '../work-kit/ItemMenu'
import { write } from '../work-kit/state'
import { useEpics } from './data'

// The done epics with open items, and the button that opens all of them.
function ClosedEarly({ project, epics, changed }: { project: string; epics: EpicRow[]; changed(): void }) {
  const openAll = async () => {
    let open = 0
    for (const e of epics) {
      const args = { epic: e.id, project: e.project, state: 'active' }
      if (!(await write(io, 'epic.update', args))) break
      open++
    }
    toast({ title: `${open} of ${epics.length} epics are open.` })
    changed()
  }
  return (
    <Section
      title="Closed, but not all items are done"
      count={epics.length}
      end={
        canWrite.value && (
          <Button small onClick={() => void openAll()}>
            Open all again
          </Button>
        )
      }
    >
      <EpicRows project={project} epics={epics} changed={changed} />
    </Section>
  )
}

export function ProjectEpics({ params, query }: RouteProps) {
  const project = (params.key ?? '').toUpperCase()
  const epics = useEpics(project)
  const text = query.get('q') ?? ''
  const done = query.get('done') === '1'
  const count = epics.data.value?.filter((e) => closed(e) && !openAfterClose(e)).length
  const changed = () => void epics.reload()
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
          {(list) => {
            const shown = (all: boolean) =>
              shownEpics(list, { project, mine: false, done: all }).filter((e) =>
                hasWords(text, e.shortId, e.title),
              )
            const first = shown(done).filter((e) => !openAfterClose(e))
            const early = shown(true).filter(openAfterClose)
            return (
              <div class="project-epics">
                {(first.length > 0 || early.length === 0) && (
                  <EpicRows project={project} epics={first} changed={changed} />
                )}
                {early.length > 0 && <ClosedEarly project={project} epics={early} changed={changed} />}
              </div>
            )
          }}
        </Loaded>
      </Pane>
    </>
  )
}

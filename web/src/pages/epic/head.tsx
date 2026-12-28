import { get } from '../../api/client'
import { useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { ConductRun } from '../../api/wire/conduct'
import type { EpicView } from '../../api/wire/work'
import { registry } from '../../shell/registry'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { LinkButton } from '../../ui/LinkButton'
import { PageHead } from '../../ui/PageHead'
import { toast } from '../../ui/toast'
import { io } from '../work-kit/ItemMenu'
import { write } from '../work-kit/state'
import { FieldMark, UnsentBoxes } from '../work-kit/UnsentBoxes'
import { useEpic } from './data'
import { endText } from './model'

async function run(id: string, args: object, changed: () => void): Promise<void> {
  const r = await write(io, id, args)
  if (!r) return
  toast({ title: r.summary })
  changed()
}

// "Watch the run" for an open run of the epic, else "Start a run".
function RunLink({ view }: { view: EpicView }) {
  const runs = useResource(
    'epic-runs',
    (signal) => get<ConductRun[]>('/v1/runs', { query: { open: 1 }, signal }),
    ['state/runs'],
  )
  const open = runs.data.value?.find(
    (r) => r.scope.project === view.project && r.scope.shortId === view.shortId,
  )
  if (open)
    return (
      <LinkButton kind="main" to={`run/conduct/${open.id}`}>
        Watch the run
      </LinkButton>
    )
  if (!canWrite.value || view.state === 'done') return null
  return (
    <LinkButton kind="main" to={`run/conduct/new?epic=${view.project}/${view.shortId}`}>
      Start a run
    </LinkButton>
  )
}

function Writes({ view, changed }: { view: EpicView; changed(): void }) {
  const epic = { project: view.project, epic: view.id }
  const closed = view.state === 'done' || view.state === 'canceled'
  const close = async () => {
    const yes = await ask({ title: 'Close epic', body: `Set "${view.title}" to Done?`, yes: 'Close epic' })
    if (yes) await run('epic.close', epic, changed)
  }
  return (
    <>
      {!closed && view.next && (
        <Button onClick={() => void run('session.start', { key: view.next }, changed)}>
          Start next step
        </Button>
      )}
      {closed ? (
        <Button onClick={() => void run('epic.update', { ...epic, state: 'active' }, changed)}>Reopen</Button>
      ) : (
        <Button onClick={() => void close()}>Close epic</Button>
      )}
    </>
  )
}

// The map and the timeline of the project come from a different area.
function Views({ view }: { view: EpicView }) {
  return (
    <>
      {['map', 'timeline']
        .filter((tab) => registry().has(`project/${tab}`))
        .map((tab) => (
          <LinkButton key={tab} kind="ghost" to={`project/${view.project}/${tab}?epic=${view.shortId}`}>
            {tab === 'map' ? 'Map' : 'Project timeline'}
          </LinkButton>
        ))}
    </>
  )
}

export function Head({ params }: { params: Record<string, string> }) {
  const epic = useEpic(params)
  const view = epic.data.value
  const project = params.project ?? ''
  const changed = () => void epic.reload()
  return (
    <>
      <PageHead
        title={view?.title ?? 'Epic'}
        mark={view && <FieldMark unsent={view.unsent} field="title" />}
        crumb={[
          { to: 'work/epics', label: 'Epics' },
          { to: `project/${project}`, label: project },
        ]}
        answer={view && `${view.progress.done} of ${view.progress.total} done. ${endText(view)}`}
        actions={
          view && (
            <>
              {registry().has('run') && <RunLink view={view} />}
              {canWrite.value && <Writes view={view} changed={changed} />}
              <Views view={view} />
            </>
          )
        }
      />
      {view && (
        <UnsentBoxes
          unsent={view.unsent}
          of={{ project: view.project, epic: view.id }}
          {...(canWrite.value ? { act: (id, args) => run(id, args, changed) } : {})}
        />
      )}
    </>
  )
}

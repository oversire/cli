// The rows of epics, with the progress and the next thing to do with each. Work and a project use them.
import { get } from '../../api/client'
import { type Look, useLooks } from '../../api/looks'
import { useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { ConductRun } from '../../api/wire/conduct'
import type { EpicRow } from '../../api/wire/work'
import { ask } from '../../ui/ask'
import { Bar } from '../../ui/Bar'
import { Button } from '../../ui/Button'
import { LinkButton } from '../../ui/LinkButton'
import { ProjectMark } from '../../ui/ProjectMark'
import { Row, Rows } from '../../ui/Rows'
import { Tag } from '../../ui/Tag'
import { toast } from '../../ui/toast'
import { agentsOn, closed, openAfterClose } from './epics'
import { io } from './ItemMenu'
import { useItems, useSessions } from './reads'
import { write } from './state'
import { UnsentMark } from './UnsentBoxes'
import './work-kit.css'

const date = new Intl.DateTimeFormat('en-GB', { day: 'numeric', month: 'short' })

function endText(e: EpicRow): string {
  if (e.lateDays) return `${e.lateDays} ${e.lateDays === 1 ? 'day' : 'days'} late`
  return e.targetDate ? `Ends ${date.format(new Date(`${e.targetDate}T00:00`))}` : ''
}

async function act(id: string, args: object, changed: () => void): Promise<void> {
  const r = await write(io, id, args)
  if (!r) return
  toast({ title: r.summary })
  changed()
}

// Each epic has one button: the next thing to do with it.
function Action({ epic, run, changed }: { epic: EpicRow; run: ConductRun | undefined; changed(): void }) {
  const ref = { epic: epic.id, project: epic.project }
  if (run && !closed(epic))
    return (
      <LinkButton small to={`run/conduct/${run.id}`}>
        Watch the run
      </LinkButton>
    )
  if (!canWrite.value) return null
  if (closed(epic))
    return (
      <Button small onClick={() => void act('epic.update', { ...ref, state: 'active' }, changed)}>
        Open again
      </Button>
    )
  if (epic.readyToClose) {
    const close = async () => {
      if (await ask({ title: 'Close epic', body: `Close ${epic.title}?`, yes: 'Close epic' }))
        await act('epic.close', ref, changed)
    }
    return (
      <Button small onClick={() => void close()}>
        Close epic
      </Button>
    )
  }
  const [next] = epic.next
  return next ? (
    <Button small onClick={() => void act('session.start', { key: next }, changed)}>
      Start next
    </Button>
  ) : null
}

// With no project, each row shows the mark of its project.
export function EpicRows({
  epics,
  project,
  changed,
}: {
  epics: EpicRow[]
  project?: string
  changed(): void
}) {
  const runs = useResource(
    'work.runs',
    (signal) => get<ConductRun[] | null>('/v1/runs', { query: { open: 1 }, signal }),
    ['state/runs'],
  )
  const items = useItems(false)
  const sessions = useSessions()
  const looks = useLooks()
  if (!epics.length) return <p class="empty">No epics.</p>
  return (
    <Rows label="Epics" cols={project === undefined ? 'epic' : 'epic2'}>
      {epics.map((e) => (
        <EpicLine
          key={e.id}
          epic={e}
          mark={project === undefined}
          look={looks.data.value?.[e.project]}
          run={runs.data.value?.find((r) => r.scope.shortId === e.shortId && r.scope.project === e.project)}
          agents={agentsOn(e, items.data.value?.rows ?? [], sessions.data.value ?? [])}
          changed={changed}
        />
      ))}
    </Rows>
  )
}

type LineProps = {
  epic: EpicRow
  mark: boolean
  look: Look | undefined
  run: ConductRun | undefined
  agents: number
  changed(): void
}

function EpicLine({ epic: e, mark, look, run, agents: n, changed }: LineProps) {
  // A done epic with open items shows their count. No item of it is in progress.
  const again = openAfterClose(e)
  const started = again ? 0 : e.started
  const rest = again ? `${e.total - e.done} open` : `${e.started} in progress`
  const facts = `${e.done} of ${e.total} done, ${rest}`
  const progress = [
    <span class="fact">
      {e.done} of {e.total}
    </span>,
    <Bar
      label={facts}
      parts={[
        { percent: e.total ? (e.done / e.total) * 100 : 0, state: 'pass' },
        { percent: e.total ? (started / e.total) * 100 : 0, state: 'run' },
      ]}
    />,
    (again || started > 0) && rest,
  ]
  return (
    <Row
      id={`epic:${e.project}:${e.shortId}`}
      to={`epic/${e.project}/${e.id}`}
      title={e.title}
      {...(mark && {
        lead: (
          <ProjectMark
            name={e.project}
            hue={look?.color ?? 'var(--mute)'}
            image={look?.image}
            emoji={look?.emoji}
          />
        ),
      })}
      cells={mark ? [...progress, endText(e)] : progress}
      actions={<Action epic={e} run={run} changed={changed} />}
      showActions
      end={
        <>
          {n > 0 && <span class="s m">{n === 1 ? '1 agent' : `${n} agents`}</span>}
          {/* The list of a project has a section for the epics that have open items. */}
          {closed(e) && (mark || !again) && <Tag>{e.state}</Tag>}
          {!!e.unsent?.count && <UnsentMark tracker={e.unsent.tracker} />}
        </>
      }
    />
  )
}

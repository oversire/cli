// The tab "Summary" of a project: the goal, the open epics and the next items of the queue.
import { useState } from 'preact/hooks'
import { useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { QueueProject } from '../../api/wire/plan'
import type { EpicRow } from '../../api/wire/work'
import type { RouteProps } from '../../shell/registry'
import { Bar } from '../../ui/Bar'
import { Button } from '../../ui/Button'
import { keyWidth } from '../../ui/columns'
import { Dialog } from '../../ui/Dialog'
import { Field } from '../../ui/Field'
import { Icon } from '../../ui/Icon'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import { TextArea } from '../../ui/TextArea'
import { closed } from '../work-kit/epics'
import { io } from '../work-kit/ItemMenu'
import { nextRows, useQueues, waitRows } from '../work-kit/queue'
import { read } from '../work-kit/reads'
import { write } from '../work-kit/state'
import { type Plan, useEpics, usePlan } from './data'
import { day } from './model'

function GoalDialog({ project, text, saved }: { project: string; text: string; saved(done: boolean): void }) {
  const [goal, setGoal] = useState(text)
  const save = async () => {
    if (await write(io, 'project.setNorthStar', { project, text: goal.trim() })) saved(true)
  }
  return (
    <Dialog title={`The goal of ${project}`} width={560} onClose={() => saved(false)}>
      <Field label="Goal" hint="One short text. The AI jobs read it.">
        <TextArea rows={5} value={goal} onInput={(e) => setGoal(e.currentTarget.value)} />
      </Field>
      <div class="f end">
        <Button kind="ghost" onClick={() => saved(false)}>
          Cancel
        </Button>
        <Button kind="main" disabled={!goal.trim()} onClick={() => void save()}>
          Save
        </Button>
      </div>
    </Dialog>
  )
}

function Goal({ project }: { project: string }) {
  const goal = useResource(
    `project-goal:${project}`,
    async (signal) =>
      // A project with no goal gives no data.
      (await read<{ text: string } | undefined>('project.northStar', { project }, signal)) ?? { text: '' },
    ['state/store'],
  )
  const [editing, setEditing] = useState(false)
  return (
    <Loaded of={goal}>
      {({ text }) => (
        <div class="box project-goal">
          <Icon name="star" />
          <span class="grow">{text || 'This project has no goal.'}</span>
          {canWrite.value && (
            <Button small onClick={() => setEditing(true)}>
              {text ? 'Edit' : 'Write'}
            </Button>
          )}
          {editing && (
            <GoalDialog
              project={project}
              text={text}
              saved={(done) => {
                setEditing(false)
                if (done) void goal.reload()
              }}
            />
          )}
        </div>
      )}
    </Loaded>
  )
}

function EpicProgress({
  project,
  epics,
  plan,
}: {
  project: string
  epics: EpicRow[]
  plan: Plan | undefined
}) {
  if (!epics.length) return <p class="empty">No open epics.</p>
  return (
    <Rows label="Epics" cols="epic2">
      {epics.map((e) => {
        const end = plan?.epics.find((p) => p.id === e.id)?.forecast.end
        const facts = `${e.done} of ${e.total} done, ${e.started} in progress`
        const part = (n: number) => (e.total ? (100 * n) / e.total : 0)
        return (
          <Row
            key={e.id}
            id={e.id}
            to={`epic/${project}/${e.shortId}`}
            title={e.title}
            cells={[
              <span class="fact">
                {e.done} of {e.total}
              </span>,
              <Bar
                label={facts}
                parts={[
                  { percent: part(e.done), state: 'pass' },
                  { percent: part(e.started), state: 'run' },
                ]}
              />,
              end && day(end),
            ]}
          />
        )
      })}
    </Rows>
  )
}

const NEXT = 8 // the next items of the queue that the summary shows

function NextItems({ p }: { p: QueueProject | undefined }) {
  const next = p ? nextRows(p) : []
  const rows = next.slice(0, NEXT)
  const needs = p?.needs.length ?? 0
  const waits = p ? waitRows(p).length : 0
  return (
    <>
      {rows.length === 0 ? (
        <p class="empty">The queue is empty.</p>
      ) : (
        <div style={{ '--k': keyWidth(rows.map((r) => r.key)) }}>
          <Rows label="Next in the queue" cols="short">
            {rows.map((r, i) => (
              <Row
                key={r.key}
                id={r.key}
                to={`item/${r.key}`}
                title={r.title || r.key}
                lead={<span class="s m">{i + 1}</span>}
                k={r.key}
                cells={[<span class="fact">{r.short}</span>]}
              />
            ))}
          </Rows>
        </div>
      )}
      {(needs > 0 || waits > 0) && (
        <p class="s m project-more">
          {needs > 0 && (
            <Status state="warn">
              {needs} {needs === 1 ? 'needs' : 'need'} you
            </Status>
          )}
          {needs > 0 && waits > 0 && <span aria-hidden="true">·</span>}
          {waits > 0 && (
            <span>
              {waits} {waits === 1 ? 'waits' : 'wait'} for a different item
            </span>
          )}
        </p>
      )}
    </>
  )
}

export function Summary({ params }: RouteProps) {
  const project = (params.key ?? '').toUpperCase()
  const epics = useEpics(project)
  const plan = usePlan(project)
  const queues = useQueues(project)
  const open = epics.data.value?.filter((e) => !closed(e))
  const queued = queues.data.value?.projects[0]
  return (
    <>
      <Goal project={project} />
      <div class="project-two">
        <Section
          title="Epics"
          {...(open && { count: open.length })}
          end={
            <Link class="s" to={`project/${project}/epics`}>
              All epics
            </Link>
          }
        >
          <Loaded of={epics}>
            {() => <EpicProgress project={project} epics={open ?? []} plan={plan.data.value} />}
          </Loaded>
        </Section>
        <Section
          title="Next in the queue"
          {...(queued && { count: nextRows(queued).length })}
          end={
            <Link class="s" to={`project/${project}/queue`}>
              Open the queue
            </Link>
          }
        >
          <Loaded of={queues}>{(view) => <NextItems p={view.projects[0]} />}</Loaded>
        </Section>
      </div>
    </>
  )
}

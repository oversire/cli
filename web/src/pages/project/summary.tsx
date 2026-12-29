// The tab "Summary" of a project: the goal, the epics and the next items of the queue.
import { useState } from 'preact/hooks'
import { useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { EpicRow } from '../../api/wire/work'
import type { RouteProps } from '../../shell/registry'
import { Bar } from '../../ui/Bar'
import { Button } from '../../ui/Button'
import { Dialog } from '../../ui/Dialog'
import { Field } from '../../ui/Field'
import { Icon } from '../../ui/Icon'
import { Loaded } from '../../ui/Loaded'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { TextArea } from '../../ui/TextArea'
import { io } from '../work-kit/ItemMenu'
import { read } from '../work-kit/reads'
import { write } from '../work-kit/state'
import { type Plan, useEpics, usePlan, useQueue } from './data'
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
  const open = epics.filter((e) => e.state !== 'done' && e.state !== 'canceled')
  if (!open.length) return <p class="empty">No open epics.</p>
  return (
    <Rows label="Epics">
      {open.map((e) => {
        const end = plan?.epics.find((p) => p.id === e.id)?.forecast.end
        const text = `${e.done} of ${e.total} done${end ? `, ends ${day(end)}` : ''}`
        return (
          <Row
            key={e.id}
            id={e.id}
            to={`epic/${project}/${e.shortId}`}
            title={e.title}
            sub={
              <>
                {text}
                <Bar
                  label={text}
                  parts={[{ percent: e.total ? (100 * e.done) / e.total : 0, state: 'pass' }]}
                />
              </>
            }
          />
        )
      })}
    </Rows>
  )
}

export function Summary({ params }: RouteProps) {
  const project = (params.key ?? '').toUpperCase()
  const epics = useEpics(project)
  const plan = usePlan(project)
  const queued = useQueue(project)
  return (
    <>
      <Goal project={project} />
      <div class="project-two">
        <Section title="Epics">
          <Loaded of={epics}>
            {(list) => <EpicProgress project={project} epics={list} plan={plan.data.value} />}
          </Loaded>
        </Section>
        <Section title="Next in the queue">
          <Loaded of={queued}>
            {(q) => {
              const next = q.lanes.flatMap((l) => l.entries).slice(0, 5)
              if (!next.length) return <p class="empty">The queue is empty.</p>
              return (
                <Rows label="Next in the queue" cols="short">
                  {next.map((e, i) => (
                    <Row
                      key={e.key}
                      id={e.key}
                      to={`item/${e.key}`}
                      title={e.title}
                      lead={<span class="s m">{i + 1}</span>}
                      k={e.key}
                    />
                  ))}
                </Rows>
              )
            }}
          </Loaded>
        </Section>
      </div>
    </>
  )
}

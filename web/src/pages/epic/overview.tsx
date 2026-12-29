// The tab "Overview" of an epic.
import { useState } from 'preact/hooks'
import { canWrite } from '../../api/session'
import type { EpicView } from '../../api/wire/work'
import { Bar } from '../../ui/Bar'
import { Button } from '../../ui/Button'
import { Dialog } from '../../ui/Dialog'
import { Facts } from '../../ui/Facts'
import { Field } from '../../ui/Field'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Markdown } from '../../ui/Markdown'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Select } from '../../ui/Select'
import { TextArea } from '../../ui/TextArea'
import { io } from '../work-kit/ItemMenu'
import { write } from '../work-kit/state'
import { FieldMark } from '../work-kit/UnsentBoxes'
import { type Body, withEpic } from './body'
import { useEvents, useTime, useUsage } from './data'
import { burnup, duration, endText, memberGlyph, money, nowMembers, stepLine } from './model'
import { priced } from './usageModel'

const HEALTH: Record<string, string> = { on_track: 'On track', at_risk: 'At risk', off_track: 'Off track' }

function GoalDialog({ view, reload, close }: Pick<Body, 'view' | 'reload'> & { close(): void }) {
  const [goal, setGoal] = useState(view.goal ?? '')
  const save = async () => {
    if (!(await write(io, 'epic.update', { project: view.project, epic: view.id, goal }))) return
    reload()
    close()
  }
  return (
    <Dialog title={`The goal of ${view.title}`} width={640} onClose={close}>
      <Field label="Goal" hint="Markdown.">
        <TextArea rows={10} value={goal} onInput={(e) => setGoal(e.currentTarget.value)} />
      </Field>
      <div class="f end">
        <Button kind="ghost" onClick={close}>
          Cancel
        </Button>
        <Button kind="main" onClick={() => void save()}>
          Save
        </Button>
      </div>
    </Dialog>
  )
}

function Goal({ view, reload }: Pick<Body, 'view' | 'reload'>) {
  const [editing, setEditing] = useState(false)
  return (
    <Section
      title="Goal"
      mark={<FieldMark unsent={view.unsent} field="goal" />}
      end={
        canWrite.value && (
          <Button small kind="ghost" onClick={() => setEditing(true)}>
            Edit
          </Button>
        )
      }
    >
      {view.goal ? <Markdown text={view.goal} /> : <p class="empty">No goal.</p>}
      {editing && <GoalDialog view={view} reload={reload} close={() => setEditing(false)} />}
    </Section>
  )
}

function Health({ view, reload }: Pick<Body, 'view' | 'reload'>) {
  if (!canWrite.value) return <>{HEALTH[view.health ?? ''] ?? 'Not set'}</>
  const set = async (health: string) => {
    if (await write(io, 'epic.update', { project: view.project, epic: view.id, health })) reload()
  }
  return (
    <Select
      aria-label="Health"
      value={view.health ?? ''}
      onChange={(e) => void set(e.currentTarget.value)}
      options={[
        ...(view.health ? [] : [{ value: '', label: 'Not set' }]),
        ...Object.entries(HEALTH).map(([value, label]) => ({ value, label })),
      ]}
    />
  )
}

function Progress({ view }: { view: EpicView }) {
  const { done, started, total } = view.progress
  const label = `${done} done, ${started} in progress, ${total - done - started} to go`
  const percent = (n: number) => (total ? (100 * n) / total : 0)
  return (
    <div>
      <Bar
        label={label}
        parts={[
          { percent: percent(done), state: 'pass' },
          { percent: percent(started), state: 'run' },
        ]}
      />
      <p class="s m">{label}</p>
    </div>
  )
}

function Burnup({ view }: { view: EpicView }) {
  const events = useEvents(view, 'item.state_changed,epic.*')
  return (
    <Loaded of={events}>
      {(rows) => {
        const { done, total } = view.progress
        const points = burnup(rows, view.eventKey, {
          done,
          total,
          ended: view.state === 'done',
          now: Date.now(),
          ...(view.startDate && { start: `${view.startDate}T00:00:00` }),
        })
        return (
          <figure class="burn">
            <svg
              viewBox="-2 -2 604 124"
              preserveAspectRatio="none"
              role="img"
              aria-label={`Burnup: ${done} of ${total} done`}
            >
              <polyline class="scope" points={stepLine(points, 'scope', 600, 120)} />
              <polyline class="done" points={stepLine(points, 'done', 600, 120)} />
            </svg>
            <figcaption class="s m">Solid line: done. Dashed line: scope.</figcaption>
          </figure>
        )
      }}
    </Loaded>
  )
}

function Cost({ view }: { view: EpicView }) {
  const total = useUsage(view, 'model').data.value?.total
  if (!total) return <>No data</>
  return <>{priced(total) && total.cost ? money(total.cost.usd) : 'No price'}</>
}

function Active({ view }: { view: EpicView }) {
  const time = useTime(view)
  return <>{time.data.value ? duration(time.data.value.activeMs) : 'No data'}</>
}

function Side({ view, reload }: Pick<Body, 'view' | 'reload'>) {
  const working = view.members.filter((m) => m.state === 'working').length
  return (
    <Facts
      items={[
        { term: 'Project', value: <Link to={`project/${view.project}`}>{view.project}</Link> },
        {
          term: 'Ends',
          value: (
            <>
              {endText(view)}
              <FieldMark unsent={view.unsent} field="targetDate" />
            </>
          ),
        },
        {
          term: 'Health',
          value: (
            <>
              <Health view={view} reload={reload} />
              <FieldMark unsent={view.unsent} field="health" />
            </>
          ),
        },
        { term: 'Agents', value: `${working} working` },
        { term: 'Agent time', value: <Active view={view} /> },
        { term: 'Cost', value: <Cost view={view} /> },
      ]}
    />
  )
}

export const Overview = withEpic(function OverviewBody({ view, reload }) {
  const now = nowMembers(view.members)
  return (
    <div class="epic-cols">
      <div>
        <Goal view={view} reload={reload} />
        <Progress view={view} />
        <Burnup view={view} />
        <Section title="Now" count={now.length}>
          {now.length ? (
            <Rows label="Now" cols="short">
              {now.map((m) => (
                <Row
                  key={m.key}
                  id={m.key}
                  to={`item/${m.key}`}
                  title={m.title}
                  k={m.key}
                  state={memberGlyph(m.state)}
                />
              ))}
            </Rows>
          ) : (
            <p class="empty">No agent works on this epic.</p>
          )}
        </Section>
      </div>
      <Side view={view} reload={reload} />
    </div>
  )
})

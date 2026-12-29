// The Queues tab of the Work page: the queue of each project, the next items and the plan changes.
import { useLooks } from '../../api/looks'
import { canWrite } from '../../api/session'
import type { QueueView } from '../../api/wire/plan'
import { Button } from '../../ui/Button'
import { keyWidth } from '../../ui/columns'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { ProjectMark } from '../../ui/ProjectMark'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import { nextRows, useQueues } from '../work-kit/queue'
import { Change, PauseMenu, StartButton, send, Why } from './ProjectQueue'
import { autopilotWords, slotText, timeText } from './queue'
import './plan.css'

const UP_NEXT = 3

function Lanes({ view, changed }: { view: QueueView; changed(): void }) {
  const now = new Date()
  const next = view.projects.flatMap((p) => nextRows(p).slice(0, UP_NEXT))
  const changes = view.projects.flatMap((p) => p.suggestions)
  const looks = useLooks().data.value
  const keys = [...view.projects.map((p) => p.key), ...next.map((r) => r.key)]
  return (
    <div class="plan-queue" style={{ '--k': keyWidth(keys) }}>
      <div class="f plan-wrap">
        <span class="grow">
          {view.pausedUntil && (
            <Status state="stop">All projects paused until {timeText(view.pausedUntil, now)}</Status>
          )}
        </span>
        {canWrite.value && (
          <PauseMenu label="Pause all" call={['autopilot.pauseAll', {}]} changed={changed} />
        )}
        {canWrite.value && (
          <Button onClick={() => void send([['autopilot.resumeAll', {}]], changed, true)}>Resume all</Button>
        )}
        <Link to="settings">Queue settings</Link>
      </div>
      <Section title="Projects" count={view.projects.length}>
        <Rows label="Queues of the projects" cols="lane">
          {view.projects.map((p) => {
            const words = autopilotWords(p.autopilot, now)
            const need = p.needs.length
            return (
              <Row
                key={p.key}
                id={`queue:${p.key}`}
                to={`project/${p.key}/queue`}
                title={p.name}
                k={p.key}
                lead={
                  <ProjectMark
                    name={p.key}
                    hue={looks?.[p.key]?.color ?? 'var(--mute)'}
                    image={looks?.[p.key]?.image}
                    emoji={looks?.[p.key]?.emoji}
                  />
                }
                sub={[`${words.title}.`, words.body].filter(Boolean).join(' ')}
                cells={[
                  need > 0 && <Status state="you">{need === 1 ? '1 needs you' : `${need} need you`}</Status>,
                  <span class="fact">{slotText(p)}</span>,
                ]}
              />
            )
          })}
        </Rows>
      </Section>
      <Section title="Up next" count={next.length}>
        {next.length === 0 && <p class="m">No item is ready.</p>}
        {next.length > 0 && (
          <Rows label="Next items of each queue" cols="next">
            {next.map((r) => (
              <Row
                key={r.key}
                id={`up:${r.key}`}
                to={`item/${r.key}`}
                title={r.title || r.key}
                k={r.key}
                lead={null}
                showActions
                cells={[<Why text={r.why} />]}
                actions={canWrite.value && <StartButton row={r} changed={changed} />}
              />
            ))}
          </Rows>
        )}
      </Section>
      {changes.length > 0 && (
        <Section title="Plan changes" count={changes.length}>
          {changes.map((c) => (
            <Change key={c.id} change={c} changed={changed} />
          ))}
        </Section>
      )}
    </div>
  )
}

export function Queues() {
  const queues = useQueues()
  return (
    <Loaded of={queues} empty={(v) => (v.projects.length ? undefined : 'No project is tracked.')}>
      {(view) => <Lanes view={view} changed={() => void queues.reload()} />}
    </Loaded>
  )
}

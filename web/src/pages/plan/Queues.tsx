// The Queues tab of the Work page: the queue of each project, the next items and the plan changes.
import { canWrite } from '../../api/session'
import type { QueueView } from '../../api/wire/plan'
import { Button } from '../../ui/Button'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import { useQueues } from './data'
import { Change, PauseMenu, StartButton, send } from './ProjectQueue'
import { autopilotWords, nextRows, slotText, timeText } from './queue'
import './plan.css'

const UP_NEXT = 3

function Lanes({ view, changed }: { view: QueueView; changed(): void }) {
  const now = new Date()
  const next = view.projects.flatMap((p) => nextRows(p).slice(0, UP_NEXT))
  const changes = view.projects.flatMap((p) => p.suggestions)
  return (
    <div class="plan-queue">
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
        <Rows label="Queues of the projects">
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
                state={words.state}
                sub={[`${words.title}.`, words.body].filter(Boolean).join(' ')}
                end={
                  <span class="f s">
                    {need > 0 && (
                      <Status state="you">{need === 1 ? '1 needs you' : `${need} need you`}</Status>
                    )}
                    <span class="m">{slotText(p)}</span>
                  </span>
                }
              />
            )
          })}
        </Rows>
      </Section>
      <Section title="Up next" count={next.length}>
        {next.length === 0 && <p class="m">No item is ready.</p>}
        {next.length > 0 && (
          <Rows label="Next items of each queue">
            {next.map((r) => (
              <Row
                key={r.key}
                id={`up:${r.key}`}
                to={`item/${r.key}`}
                title={r.title || r.key}
                k={r.key}
                showActions
                end={<span class="s m">{r.why}</span>}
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

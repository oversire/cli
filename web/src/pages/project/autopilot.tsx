// The "Autopilot" switch of a project. It shows a dry run before it turns on.
import { useState } from 'preact/hooks'
import { useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { AutopilotPreview, AutopilotStatus } from '../../api/wire/app-call'
import { Button } from '../../ui/Button'
import { Dialog } from '../../ui/Dialog'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Switch } from '../../ui/Switch'
import { io } from '../work-kit/ItemMenu'
import { read } from '../work-kit/reads'
import { write } from '../work-kit/state'
import { day } from './model'

function Preview({ p }: { p: AutopilotPreview }) {
  return (
    <>
      {p.refusal && <p role="alert">{p.refusal}</p>}
      <p class="m">
        {p.slots} {p.slots === 1 ? 'slot' : 'slots'}.
        {p.merge && ' It merges on the home machine. It does not push.'}
        {p.forecastEnd && ` Ends about ${day(p.forecastEnd)}.`}
      </p>
      {p.order.length ? (
        <ol class="project-order">
          {p.order.map((o) => (
            <li key={o.key}>
              <Link to={`item/${o.key}`}>{o.key}</Link>
              {o.critical && ' on the critical path'}
            </li>
          ))}
        </ol>
      ) : (
        <p class="empty">No item is ready.</p>
      )}
      {p.stops && (
        <ul class="s m project-stops">
          {p.stops.map((s) => (
            <li key={s}>{s}</li>
          ))}
        </ul>
      )}
    </>
  )
}

function TurnOn({ project, done }: { project: string; done(turned: boolean): void }) {
  const preview = useResource(
    `project-preview:${project}`,
    (signal) => read<AutopilotPreview>('autopilot.preview', { project }, signal),
    ['state/store'],
  )
  const on = async () => {
    if (await write(io, 'autopilot.set', { project, on: true })) done(true)
  }
  return (
    <Dialog title={`Turn on autopilot for ${project}`} width={560} onClose={() => done(false)}>
      <Loaded of={preview}>{(p) => <Preview p={p} />}</Loaded>
      <div class="f end">
        <Button kind="ghost" onClick={() => done(false)}>
          Cancel
        </Button>
        <Button
          kind="main"
          disabled={!preview.data.value || Boolean(preview.data.value.refusal)}
          onClick={() => void on()}
        >
          Turn on
        </Button>
      </div>
    </Dialog>
  )
}

export function Autopilot({ project }: { project: string }) {
  const status = useResource(
    `project-autopilot:${project}`,
    (signal) => read<AutopilotStatus>('autopilot.get', { project }, signal),
    ['state/store', `project/${project}`],
  )
  const [asked, setAsked] = useState(false)
  const s = status.data.value
  if (!s) return null
  const on = s.state !== 'off'
  const set = async (next: boolean) => {
    if (next) setAsked(true)
    else if (await write(io, 'autopilot.set', { project, on: false })) void status.reload()
  }
  return (
    <>
      {canWrite.value ? (
        <Switch label="Autopilot" checked={on} onChange={(next) => void set(next)} />
      ) : (
        <span class="m">Autopilot {s.state}</span>
      )}
      {s.state === 'paused' && <span class="s m">Paused{s.until && ` until ${day(s.until)}`}</span>}
      {asked && (
        <TurnOn
          project={project}
          done={(turned) => {
            setAsked(false)
            if (turned) void status.reload()
          }}
        />
      )}
    </>
  )
}

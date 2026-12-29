import { get } from '../../api/client'
import { type Look, useLooks } from '../../api/looks'
import { useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { ConductRun } from '../../api/wire/conduct'
import type { EpicRow } from '../../api/wire/work'
import type { RouteProps } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { ask } from '../../ui/ask'
import { Bar } from '../../ui/Bar'
import { Button } from '../../ui/Button'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { Pane } from '../../ui/Pane'
import { ProjectMark } from '../../ui/ProjectMark'
import { Row, Rows } from '../../ui/Rows'
import { Select } from '../../ui/Select'
import { Switch } from '../../ui/Switch'
import { Tag } from '../../ui/Tag'
import { toast } from '../../ui/toast'
import { io } from '../work-kit/ItemMenu'
import { epicList } from '../work-kit/reads'
import { write } from '../work-kit/state'
import { UnsentMark } from '../work-kit/UnsentBoxes'
import { useItems, useSessions } from './data'
import { agentsOn, closed, shownEpics } from './model'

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
        Reopen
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

type EpicsProps = {
  epics: EpicRow[]
  looks: Record<string, Look> | undefined
  runs: ConductRun[]
  agents(epic: EpicRow): number
  changed(): void
}

function List({ epics, looks, runs, agents, changed }: EpicsProps) {
  if (!epics.length) return <p class="empty">No epics.</p>
  return (
    <div class="work-epics">
      <Rows label="Epics">
        {epics.map((e) => {
          const look = looks?.[e.project]
          const facts = `${e.done} of ${e.total} done, ${e.started} in progress`
          const n = agents(e)
          return (
            <Row
              key={e.id}
              id={`epic:${e.project}:${e.shortId}`}
              to={`epic/${e.project}/${e.id}`}
              title={e.title}
              sub={
                <span class="work-epic">
                  <ProjectMark name={e.project} hue={look?.color ?? 'var(--mute)'} image={look?.image} />
                  <span>{facts}</span>
                  <Bar
                    label={facts}
                    parts={[
                      { percent: e.total ? (e.done / e.total) * 100 : 0, state: 'pass' },
                      { percent: e.total ? (e.started / e.total) * 100 : 0, state: 'run' },
                    ]}
                  />
                </span>
              }
              actions={
                <Action
                  epic={e}
                  run={runs.find((r) => r.scope.shortId === e.shortId && r.scope.project === e.project)}
                  changed={changed}
                />
              }
              showActions
              end={
                <>
                  {!!e.unsent?.count && <UnsentMark tracker={e.unsent.tracker} />}
                  {closed(e) && <Tag>{e.state}</Tag>}
                  <span class="s m">{endText(e)}</span>
                  {n > 0 && <span class="s m">{n === 1 ? '1 agent' : `${n} agents`}</span>}
                </>
              }
            />
          )
        })}
      </Rows>
    </div>
  )
}

export function EpicsTab({ query }: RouteProps) {
  const filter = {
    project: query.get('project') ?? '',
    mine: query.get('mine') === '1',
    done: query.get('done') === '1',
  }
  const epics = useResource('work.epics', (signal) => epicList({}, signal), [
    'state/feed',
    'state/sessions',
    'state/store',
  ])
  const runs = useResource(
    'work.runs',
    (signal) => get<ConductRun[] | null>('/v1/runs', { query: { open: 1 }, signal }),
    ['state/runs'],
  )
  const items = useItems(false)
  const sessions = useSessions()
  const looks = useLooks()
  const projects = [...new Set((epics.data.value ?? []).map((e) => e.project))].sort()
  return (
    <>
      <div class="tools">
        <Select
          aria-label="Project"
          value={filter.project}
          onChange={(e) => setQuery({ project: e.currentTarget.value || undefined })}
          options={[{ value: '', label: 'All projects' }, ...projects.map((p) => ({ value: p, label: p }))]}
        />
        <Switch
          label="Mine"
          checked={filter.mine}
          onChange={(on) => setQuery({ mine: on ? '1' : undefined })}
        />
        <Switch
          label="Show done"
          checked={filter.done}
          onChange={(on) => setQuery({ done: on ? '1' : undefined })}
        />
      </div>
      <Pane>
        <Loaded of={epics}>
          {(data) => (
            <List
              epics={shownEpics(data, filter)}
              looks={looks.data.value}
              runs={runs.data.value ?? []}
              agents={(e) => agentsOn(e, items.data.value?.rows ?? [], sessions.data.value ?? [])}
              changed={() => void epics.reload()}
            />
          )}
        </Loaded>
      </Pane>
    </>
  )
}

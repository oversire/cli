import { get } from '../../../api/client'
import { useResource } from '../../../api/resource'
import type { AgentList } from '../../../api/wire/agents'
import type { AutopilotStatus, ProjectRunbooks } from '../../../api/wire/app-call'
import type { AgentModels, RuntimeAgentsPage } from '../../../api/wire/daemon'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { readAction, run, useProjectRead } from './data'
import { type SectionProps, SelectRow, SwitchRow, TextRow } from './parts'

type Book = { id: string; name: string; steps: string[] }
type Sessions = { agent?: string; model?: string }

const title = (b: Book) => `${b.name} (${b.steps.length} ${b.steps.length === 1 ? 'step' : 'steps'})`

// The agent kinds of Orca have the name "orca:<id>".
const orcaID = (agent: string) => (agent.startsWith('orca:') ? agent.slice(5) : undefined)

function AgentRows({ project, value }: SectionProps) {
  const sessions = useProjectRead<Sessions>('project.sessions', project)
  const agents = useResource(
    'pset-agents',
    async (signal) => {
      const own = await get<AgentList>('/v1/agents', { signal })
      // A machine with no Orca has no agent kinds.
      const orca = await get<RuntimeAgentsPage>('/v1/runtimes/orca/agents', { signal }).catch(() => undefined)
      return [
        ...own.agents.map((a) => ({ value: a.def.name, label: a.def.name })),
        ...(orca?.agents ?? []).map((a) => ({ value: `orca:${a.id}`, label: `${a.name} (Orca)` })),
      ]
    },
    ['state/store'],
  )
  const agent = sessions.data.value?.agent ?? ''
  const used = agent || value.runtime?.agent || 'claude'
  const models = useResource(
    `pset-models:${used}`,
    (signal) => {
      const orca = orcaID(used)
      return get<AgentModels>(
        orca
          ? `/v1/runtimes/orca/agents/${encodeURIComponent(orca)}/models`
          : `/v1/agents/${encodeURIComponent(used)}/models`,
        { signal },
      )
    },
    ['state/store'],
  )
  const model = sessions.data.value?.model ?? ''
  const setAgent = async (next: string) => {
    if (!(await run('project.setRunbooks', { project, agent: next }))) return
    // Another agent starts with its default model.
    if (model && next !== agent) await run('project.setSessions', { project, model: '' })
    await sessions.reload()
  }
  const setModel = async (next: string) => {
    await run('project.setSessions', { project, model: next })
    await sessions.reload()
  }
  const list = agents.data.value ?? []
  const listed = (models.data.value?.models ?? []).filter((m) => m.id !== 'default')
  return (
    <>
      <SelectRow
        label="One session agent"
        help="The agent that the runtime starts for one session of this project."
        value={agent}
        disabled={!sessions.data.value}
        options={[
          { value: '', label: `App default (${value.runtime?.agent || 'claude'})` },
          ...list,
          ...(agent && !list.some((a) => a.value === agent) ? [{ value: agent, label: agent }] : []),
        ]}
        onChange={(v) => void setAgent(v)}
      />
      <SelectRow
        label="Model"
        help={models.data.value?.reason ?? 'The model of the agent for this project.'}
        value={model}
        disabled={!sessions.data.value}
        options={[
          { value: '', label: 'Agent default' },
          ...listed.map((m) => ({ value: m.id, label: m.name ?? m.id })),
          ...(model && !listed.some((m) => m.id === model) ? [{ value: model, label: model }] : []),
        ]}
        onChange={(v) => void setModel(v)}
      />
    </>
  )
}

export function Work(props: SectionProps) {
  const { project, value, local, set } = props
  const books = useResource('pset-runbooks', (signal) => readAction<Book[]>('runbook.list', {}, signal), [
    'state/store',
    'state/feed',
  ])
  const picked = useProjectRead<ProjectRunbooks>('project.runbooks', project)
  const pilot = useProjectRead<AutopilotStatus>('autopilot.get', project)
  const setRunbooks = async (change: object) => {
    await run('project.setRunbooks', { project, ...change })
    await picked.reload()
  }
  const setPilot = async (id: string, args: object) => {
    await run(id, { project, ...args })
    await pilot.reload()
  }
  const prompt = value.runtime?.prompt ?? ''
  return (
    <>
      <Section title="Runbooks and agent">
        <div class="fm">
          <Loaded of={picked}>
            {(p) => {
              const options = (books.data.value ?? []).map((b) => ({ value: b.id, label: title(b) }))
              return (
                <>
                  <SelectRow
                    label="Plan with"
                    help="The plan of the map, and items with no spec."
                    value={p.plan ?? ''}
                    options={options}
                    onChange={(plan) => void setRunbooks({ plan })}
                  />
                  <SelectRow
                    label="Ship with"
                    help="The ship of the map, Start and the queue."
                    value={p.ship ?? ''}
                    options={options}
                    onChange={(ship) => void setRunbooks({ ship })}
                  />
                  <SelectRow
                    label="An item with no spec"
                    value={p.noSpec}
                    options={[
                      { value: 'plan', label: 'Plan it first, then ship it' },
                      { value: 'hold', label: 'Hold it until I plan it' },
                    ]}
                    onChange={(noSpec) => void setRunbooks({ noSpec })}
                  />
                </>
              )
            }}
          </Loaded>
          <AgentRows {...props} />
        </div>
      </Section>
      <Section title="Autopilot">
        <p class="s m">The switch of this project is at the top of the page.</p>
        <Loaded of={pilot}>
          {(a) => (
            <div class="fm">
              <SelectRow
                label="Slots for agents"
                help="How many sessions of this project run at a time."
                value={String(a.slots)}
                options={['1', '2', '3', '4'].map((n) => ({ value: n, label: n }))}
                onChange={(n) => void setPilot('queue.setSlots', { slots: Number(n) })}
              />
              <SwitchRow
                label="Let agents turn on autopilot"
                help="With no question. Off: OverSire asks you each time."
                checked={a.agentsMay ?? false}
                onChange={(on) => void setPilot('autopilot.agents', { on })}
              />
            </div>
          )}
        </Loaded>
      </Section>
      <Section title="Agent sessions">
        <div class="fm">
          <SwitchRow
            label="Use the default prompt"
            help={prompt}
            checked={local.prompt === undefined}
            onChange={(on) => void set(['prompt'], on ? null : prompt)}
          />
          {local.prompt !== undefined && (
            <TextRow
              label="Prompt"
              help="Placeholders: {url}, {group}, {key}, {title}."
              value={local.prompt}
              lines={3}
              onSave={(text) => void set(['prompt'], text)}
            />
          )}
        </div>
      </Section>
    </>
  )
}

// The page AI for short jobs: the engine, its key and the jobs that use it.
import { useState } from 'preact/hooks'
import { get, send } from '../../../api/client'
import { type Resource, useResource } from '../../../api/resource'
import { canWrite } from '../../../api/session'
import type { AgentModels } from '../../../api/wire/daemon'
import { Button } from '../../../ui/Button'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { Status } from '../../../ui/Status'
import { toast } from '../../../ui/toast'
import { HomeOnly } from '../frame/HomeOnly'
import { SecretDialog } from '../frame/SecretDialog'
import { SettingRow } from '../frame/SettingRow'
import { SettingsBody, useSettings } from '../frame/useSettings'
import { act, readAction, runAction, useAction } from './api'
import { options, plural } from './model'
import { PickRow, PromptRow, SwitchRow, TextRow } from './parts'

type State = {
  enabled: boolean
  ready: boolean
  engines: { id: string; label: string; ready: boolean; why?: string }[]
  keyPrint?: string
  today: { calls: number; input: number; output: number }
}

type CLI = { harness: string; name: string; version?: string; jobs: boolean }

type Engine = {
  enabled?: boolean
  engine?: string
  cliHarness?: string
  cliModel?: string
  cliEffort?: string
  cliLimitPause?: number
  fallback?: string
  format?: string
  baseURL?: string
  model?: string
  effort?: string
  maxTokens?: number
  extraContext?: string
}

type Change = (values: Record<string, unknown>) => void

export function AI() {
  const status = useAction<State>('ai.status')
  const clis = useAction<CLI[]>('ai.clis')
  const engine = useSettings('engine')
  const jobs = useSettings('aiJobs')
  return (
    <>
      <Loaded of={status}>{(s) => <Today state={s} />}</Loaded>
      <SettingsBody of={engine.book} page="ai">
        {(shown) => (
          <Engines
            value={shown.value as Engine}
            set={(values) => void engine.set(values).then(() => status.reload())}
            status={status}
            clis={clis}
          />
        )}
      </SettingsBody>
      <SettingsBody of={jobs.book} page="ai">
        {(shown) => <Jobs value={shown.value as JobValues} set={(values) => void jobs.set(values)} />}
      </SettingsBody>
    </>
  )
}

function Today({ state }: { state: State }) {
  const { calls, input, output } = state.today
  const why = state.engines.find((e) => e.why)?.why
  const word = state.ready ? 'AI is on' : state.enabled ? 'No engine can run' : 'AI is off'
  return (
    <div class="note" role="status">
      <Status state={state.ready ? 'pass' : state.enabled ? 'warn' : 'idle'}>{word}</Status>
      <span class="grow s m">
        {state.enabled && !state.ready && why ? `${why} ` : ''}
        Today: {plural(calls, 'call')}, {input.toLocaleString('en-US')} tokens in,{' '}
        {output.toLocaleString('en-US')} out.
      </span>
    </div>
  )
}

type EnginesProps = { value: Engine; set: Change; status: Resource<State>; clis: Resource<CLI[]> }

function Engines({ value, set, status, clis }: EnginesProps) {
  const [busy, setBusy] = useState(false)
  const engine = value.engine ?? 'apiKey'
  const chosen = value.enabled ? engine : 'off'
  const test = async () => {
    setBusy(true)
    try {
      const summary = await runAction('ai.test', { engine: engine === 'localCLI' ? 'local-cli' : 'api-key' })
      toast({ title: summary, state: 'pass' })
    } catch (err) {
      toast({ title: 'The test failed', body: (err as Error).message, state: 'fail' })
    }
    await status.reload()
    setBusy(false)
  }
  return (
    <>
      <Section
        title="Engine"
        end={
          <Button small disabled={busy || !canWrite.value} onClick={() => void test()}>
            {busy ? 'Testing' : 'Test'}
          </Button>
        }
      >
        <div class="fm">
          <PickRow
            label="Engine"
            help="A test that passes turns the engine on."
            value={chosen}
            options={[
              { value: 'off', label: 'Off' },
              { value: 'localCLI', label: 'Agent CLI on the home machine' },
              { value: 'apiKey', label: 'API key' },
            ]}
            onPick={(v) => set(v === 'off' ? { enabled: false } : { engine: v, enabled: true })}
          />
        </div>
      </Section>
      {engine === 'localCLI' ? (
        <Local value={value} set={set} clis={clis} />
      ) : (
        <Remote value={value} set={set} status={status} />
      )}
      <PromptRow
        label="Extra context"
        help="Each short job gets this text. For example: the words of your team."
        value={value.extraContext ?? ''}
        onSave={(v) => set({ extraContext: v })}
      />
    </>
  )
}

function Local({ value, set, clis }: { value: Engine; set: Change; clis: Resource<CLI[]> }) {
  const [busy, setBusy] = useState(false)
  const harness = value.cliHarness ?? ''
  const models = useResource(
    `agent-models:${harness}`,
    async (signal) =>
      harness
        ? await get<AgentModels>(`/v1/agents/${encodeURIComponent(harness)}/models`, { signal })
        : undefined,
    {},
  )
  const detect = async () => {
    setBusy(true)
    await act('', () => readAction('ai.clis', { refresh: true }), clis)
    setBusy(false)
  }
  return (
    <Section
      title="Agent CLI"
      end={
        <Button small disabled={busy} onClick={() => void detect()}>
          {busy ? 'Looking' : 'Detect again'}
        </Button>
      }
    >
      <div class="fm">
        <PickRow
          label="Program"
          value={harness}
          options={options(
            (clis.data.value ?? [])
              .filter((c) => c.jobs && c.version)
              .map((c) => ({ value: c.harness, label: c.name })),
            harness,
          )}
          onPick={(v) => set({ cliHarness: v, cliModel: '' })}
        />
        <TextRow
          label="Model of the program"
          help="Empty: the program chooses."
          list="ag-cli-models"
          value={value.cliModel ?? ''}
          onSave={(v) => set({ cliModel: v.trim() })}
        />
        <datalist id="ag-cli-models">
          {models.data.value?.models.map((m) => (
            <option key={m.id} value={m.id}>
              {m.name ?? m.id}
            </option>
          ))}
        </datalist>
        <PickRow
          label="Effort"
          value={value.cliEffort ?? ''}
          options={options(
            [
              { value: '', label: 'Default' },
              { value: 'low', label: 'Low' },
              { value: 'medium', label: 'Medium' },
              { value: 'high', label: 'High' },
            ],
            value.cliEffort ?? '',
          )}
          onPick={(v) => set({ cliEffort: v })}
        />
        <PickRow
          label="If it fails"
          value={value.fallback ?? 'apiKey'}
          options={options(
            [
              { value: 'apiKey', label: 'Use the API key' },
              { value: 'wait', label: 'Wait' },
              { value: 'skip', label: 'Skip the job' },
            ],
            value.fallback ?? 'apiKey',
          )}
          onPick={(v) => set({ fallback: v })}
        />
        <PickRow
          label="Plan limit"
          help="Jobs wait when the use of the account is above this."
          value={String(value.cliLimitPause ?? '')}
          options={options(
            [70, 80, 90, 95].map((v) => ({ value: String(v), label: `${v}%` })),
            String(value.cliLimitPause ?? ''),
          )}
          onPick={(v) => set({ cliLimitPause: Number(v) })}
        />
      </div>
    </Section>
  )
}

function Remote({ value, set, status }: { value: Engine; set: Change; status: Resource<State> }) {
  const format = value.format ?? 'openai'
  return (
    <Section title="API">
      <div class="fm">
        <PickRow
          label="Format"
          value={format}
          options={options(
            [
              { value: 'openai', label: 'OpenAI' },
              { value: 'anthropic', label: 'Anthropic' },
            ],
            format,
          )}
          onPick={(v) => set({ format: v })}
        />
        <TextRow
          label="Address"
          help="Empty: the address of the provider."
          value={value.baseURL ?? ''}
          onSave={(v) => set({ baseURL: v.trim() })}
        />
        <TextRow label="Model" value={value.model ?? ''} onSave={(v) => set({ model: v.trim() })} />
        <ApiKey format={format} baseURL={value.baseURL ?? ''} status={status} />
        {format === 'openai' ? (
          <PickRow
            label="Reasoning effort"
            value={value.effort ?? ''}
            options={options(['none', 'minimal', 'low', 'medium', 'high'], value.effort ?? '')}
            onPick={(v) => set({ effort: v })}
          />
        ) : (
          <TextRow
            label="Max tokens"
            type="number"
            value={String(value.maxTokens ?? '')}
            onSave={(v) => {
              if (Number(v) > 0) set({ maxTokens: Math.round(Number(v)) })
            }}
          />
        )}
      </div>
    </Section>
  )
}

type KeyProps = { format: string; baseURL: string; status: Resource<State> }

// The key is write only. The daemon tells only that one is set.
function ApiKey({ format, baseURL, status }: KeyProps) {
  const [open, setOpen] = useState(false)
  const has = !!status.data.value?.keyPrint
  const put = async (key: string) => {
    await send('PUT', '/v1/ai/key', { key, ...(key && baseURL && { format, baseURL }) })
    await status.reload()
  }
  return (
    <SettingRow label="API key" help={has ? 'A key is set.' : 'No key is set.'}>
      {(c) => (
        <HomeOnly>
          <span class="f">
            <Button
              id={c.id}
              aria-describedby={c['aria-describedby']}
              disabled={c.disabled}
              onClick={() => setOpen(true)}
            >
              {has ? 'Replace key' : 'Set key'}
            </Button>
            {has && (
              <Button
                kind="ghost"
                disabled={c.disabled}
                onClick={() => void act('Removed the key', () => put(''))}
              >
                Remove key
              </Button>
            )}
          </span>
          {open && <SecretDialog title="API key" onSave={put} onClose={() => setOpen(false)} />}
        </HomeOnly>
      )}
    </SettingRow>
  )
}

type JobValues = Partial<Record<string, boolean>> & { digestHour?: number }

const JOBS: [string, [string, string][]][] = [
  [
    'Sessions',
    [
      ['agentChecks', 'Session status'],
      ['intakeAgent', 'Intake agent'],
      ['sessionSummary', 'Session summary'],
    ],
  ],
  [
    'CI',
    [
      ['ciExplain', 'Explain failures'],
      ['flaky', 'Flaky workflows'],
      ['digest', 'Morning digest'],
    ],
  ],
  [
    'New items',
    [
      ['titleAndFields', 'Title and fields'],
      ['tidy', 'Tidy the text'],
      ['pickProject', 'Pick the project'],
    ],
  ],
]

const HOURS = [5, 6, 7, 8, 9, 10, 11]

function Jobs({ value, set }: { value: JobValues; set: Change }) {
  return (
    <>
      {JOBS.map(([title, list]) => (
        <Section key={title} title={`Use AI for: ${title}`}>
          <div class="fm">
            {list.map(([key, label]) => (
              <SwitchRow
                key={key}
                label={label}
                checked={value[key] ?? false}
                onChange={(on) => set({ [key]: on })}
              />
            ))}
            {title === 'CI' && (
              <PickRow
                label="Digest time"
                value={String(value.digestHour ?? '')}
                options={options(
                  HOURS.map((h) => ({ value: String(h), label: `${h}:00` })),
                  String(value.digestHour ?? ''),
                )}
                onPick={(v) => set({ digestHour: Number(v) })}
              />
            )}
          </div>
        </Section>
      ))}
    </>
  )
}

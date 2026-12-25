// The page Agents: the agent programs, the named agents and the settings of the agent work.
import { useState } from 'preact/hooks'
import { ApiError, get, send } from '../../../api/client'
import { type Resource, useResource } from '../../../api/resource'
import { canWrite } from '../../../api/session'
import type { AgentAccountsPage } from '../../../api/wire/agent-account'
import type { AgentTestResult, AgentView, AgentList as AgentViews } from '../../../api/wire/agents'
import type { AgentModels, AgentSecretKey } from '../../../api/wire/daemon'
import type { PricesPage } from '../../../api/wire/prices'
import type { AgentDef } from '../../../api/wire/store'
import { ask } from '../../../ui/ask'
import { Button } from '../../../ui/Button'
import { Dialog } from '../../../ui/Dialog'
import { Field } from '../../../ui/Field'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { Select } from '../../../ui/Select'
import { TextArea } from '../../../ui/TextArea'
import { TextInput } from '../../../ui/TextInput'
import { toast } from '../../../ui/toast'
import { SecretDialog } from '../frame/SecretDialog'
import { SettingsBody, useSettings } from '../frame/useSettings'
import { act, readAction, saveWhole, useAction, useGet, useMachines, useSecrets, write } from './api'
import {
  type AgentDraft,
  agentBody,
  agentDraft,
  dateTime,
  droppedSecrets,
  effortOptions,
  envDrafts,
  envOf,
  MODE_WORDS,
  modeOptions,
  type Opt,
  options,
  secretKeys,
  usd,
} from './model'
import {
  EnvRows,
  FormError,
  Item,
  List,
  MachineChecks,
  PickRow,
  PromptRow,
  SwitchRow,
  TextRow,
} from './parts'

type CLI = {
  harness: string
  name: string
  version?: string
  supported: boolean
  ready: boolean
  detail?: string
  jobs: boolean
}

const path = (name: string) => `/v1/agents/${encodeURIComponent(name)}` as const

const secretPath = (s: { agent: string; key: string }) =>
  `/v1/agent-secrets/shared/${encodeURIComponent(s.agent)}/${encodeURIComponent(s.key)}` as const

// The secrets of one agent. "*" holds those of all agents.
const ofAgent = (secrets: AgentSecretKey[], agent: string) =>
  secrets.filter((s) => s.scope === 'shared' && s.agent === agent)

export function Agents() {
  const agents = useGet<AgentViews>('/v1/agents')
  const clis = useAction<CLI[]>('ai.clis')
  const settings = useSettings('agents')
  const projects = useSettings('projects')
  return (
    <>
      <Programs clis={clis} />
      <Named agents={agents} clis={clis.data.value ?? []} />
      <AllEnv />
      <SettingsBody of={projects.book} page="agents">
        {(shown) => (
          <Defaults
            runtime={(shown.value.runtime ?? {}) as Record<string, string>}
            agents={(agents.data.value?.agents ?? []).map((a) => a.def.name)}
            set={(key, value) => void projects.set({ [`runtime.${key}`]: value })}
          />
        )}
      </SettingsBody>
      <SettingsBody of={settings.book} page="agents">
        {(shown) => <Work value={shown.value as AgentSettings} set={(values) => void settings.set(values)} />}
      </SettingsBody>
    </>
  )
}

const programState = (c: CLI) => {
  if (!c.supported) return 'Version not supported'
  return c.ready ? 'Ready' : 'Not ready'
}

function Programs({ clis }: { clis: Resource<CLI[]> }) {
  const [busy, setBusy] = useState(false)
  const detect = async () => {
    setBusy(true)
    await act('', () => readAction('ai.clis', { refresh: true }), clis)
    setBusy(false)
  }
  return (
    <Section
      title="Agent programs"
      end={
        <Button small disabled={busy} onClick={() => void detect()}>
          {busy ? 'Looking' : 'Detect again'}
        </Button>
      }
    >
      <Loaded of={clis}>
        {(list) => {
          const missing = list.filter((c) => !c.version).map((c) => c.name)
          return (
            <>
              <List label="Agent programs">
                {list
                  .filter((c) => c.version)
                  .map((c) => (
                    <Item
                      key={c.harness}
                      title={<b>{c.name}</b>}
                      sub={[programState(c), c.version, c.jobs && !c.ready ? c.detail : undefined]
                        .filter(Boolean)
                        .join(' · ')}
                    />
                  ))}
              </List>
              {missing.length > 0 && <p class="s m">Not installed: {missing.join(', ')}.</p>}
            </>
          )
        }}
      </Loaded>
    </Section>
  )
}

type Editing = { opened?: AgentDef; draft: AgentDraft; round: number; note?: string }

function Named({ agents, clis }: { agents: Resource<AgentViews>; clis: CLI[] }) {
  const accounts = useGet<AgentAccountsPage>('/v1/agent-accounts')
  const prices = useGet<PricesPage>('/v1/prices')
  const [editing, setEditing] = useState<Editing>()
  const open = (draft: AgentDraft, opened?: AgentDef, note?: string) =>
    setEditing((e) => ({
      draft,
      round: (e?.round ?? 0) + 1,
      ...(opened && { opened }),
      ...(note && { note }),
    }))
  const off = !canWrite.value
  const price = (name: string) => {
    const p = prices.data.value?.agents.find((a) => a.agent === name)
    if (p?.kind === 'subscription' && p.fee !== undefined) return `${usd(p.fee)} ${p.period ?? ''}`
    return p?.card ? `card ${p.card}` : undefined
  }
  const line = ({ def, accountLabel, usedBy }: AgentView) =>
    [
      clis.find((c) => c.harness === def.cli)?.name ?? (def.cli || 'Terminal only'),
      accountLabel ?? def.account,
      def.model ?? 'auto model',
      def.effort && `effort ${def.effort}`,
      def.mode && MODE_WORDS[def.mode],
      def.runsOn?.length ? `on ${def.runsOn.join(', ')}` : undefined,
      usedBy.length ? `used by ${usedBy.join(', ')}` : undefined,
      price(def.name),
    ]
      .filter(Boolean)
      .join(' · ')

  return (
    <Section
      title="Agents"
      {...(agents.data.value && { count: agents.data.value.agents.length })}
      end={
        <Button small icon="plus" disabled={off} onClick={() => open(agentDraft())}>
          New agent
        </Button>
      }
    >
      <Loaded of={agents} empty={(d) => (d.agents.length ? undefined : 'No agent has a name yet.')}>
        {({ agents: list }) => (
          <List label="Agents">
            {list.map((a) => (
              <Item key={a.def.name} title={<b>{a.def.name}</b>} sub={line(a)}>
                <Button
                  small
                  aria-label={`Edit ${a.def.name}`}
                  onClick={() => open(agentDraft(a.def), a.def)}
                >
                  Edit
                </Button>
                <TestButton name={a.def.name} />
              </Item>
            ))}
          </List>
        )}
      </Loaded>
      {editing && (
        <AgentEditor
          key={editing.round}
          {...editing}
          clis={clis}
          accounts={accounts.data.value}
          agents={agents}
          onClose={() => setEditing(undefined)}
          onOpen={open}
        />
      )}
    </Section>
  )
}

function TestButton({ name }: { name: string }) {
  const [busy, setBusy] = useState(false)
  const test = async () => {
    setBusy(true)
    try {
      const r = await send<AgentTestResult>('POST', `${path(name)}/test`, {})
      toast(
        r.ok
          ? { title: `${name} answered in ${r.ms} ms`, body: r.text ?? '', state: 'pass' }
          : { title: `${name} did not answer`, body: r.error ?? '', state: 'fail' },
      )
    } catch (err) {
      toast({ title: `${name} did not answer`, body: (err as Error).message, state: 'fail' })
    }
    setBusy(false)
  }
  return (
    <Button small disabled={busy || !canWrite.value} aria-label={`Test ${name}`} onClick={() => void test()}>
      {busy ? 'Testing' : 'Test'}
    </Button>
  )
}

type EditorProps = Editing & {
  clis: CLI[]
  accounts: AgentAccountsPage | undefined
  agents: Resource<AgentViews>
  onClose(): void
  onOpen(draft: AgentDraft, opened?: AgentDef, note?: string): void
}

function AgentEditor({ opened, draft, note, clis, accounts, agents, onClose, onOpen }: EditorProps) {
  const [d, setDraft] = useState(draft)
  const [error, setError] = useState<string>()
  const [secretKey, setSecretKey] = useState<string>()
  const secrets = useSecrets()
  const machines = useMachines()
  const models = useResource(
    `agent-models:${d.cli}`,
    async (signal) =>
      d.cli
        ? await get<AgentModels>(`/v1/agents/${encodeURIComponent(d.cli)}/models`, { signal })
        : undefined,
    [],
  )
  const off = !canWrite.value
  const set = (part: Partial<AgentDraft>) => setDraft((old) => ({ ...old, ...part }))
  const accountDefs = (accounts?.defined ?? []).map((a) => a.def).filter((a) => a.harness === d.cli)
  const account = accountDefs.find((a) => a.id === d.account)
  const modelList: Opt[] = [
    ...(models.data.value?.models ?? []).map((m) => ({ value: m.id, label: m.name ?? m.id })),
    ...Object.entries(account?.models ?? {}).map(([alias, id]) => ({ value: alias, label: id })),
  ]
  const stored = opened ? ofAgent(secrets.data.value?.secrets ?? [], opened.name) : []

  const save = async () => {
    const body = agentBody(d, opened)
    const failed = await write(
      `Saved ${body.name}`,
      async () => {
        await saveWhole({
          path: path(body.name),
          opened,
          pick: (v) => (v as AgentView).def,
          body,
          taken: `An agent with the name ${body.name} is in this list. Use another name.`,
        })
        for (const s of droppedSecrets(secretKeys(opened), secretKeys(body), stored)) {
          await send('DELETE', secretPath(s))
        }
      },
      agents,
      secrets,
    )
    if (failed) return setError(failed)
    // A new secret row has no value yet: the form stays open for it.
    const saved = agents.data.peek()?.agents.find((a) => a.def.name === body.name)?.def
    const known = ofAgent(secrets.data.peek()?.secrets ?? [], body.name)
    const before = secretKeys(opened)
    const missing = secretKeys(saved).some((k) => !before.includes(k) && !known.some((s) => s.key === k))
    // The toast is under the dialog, so the form tells that the save worked.
    if (saved && missing) onOpen(agentDraft(saved), saved, 'Saved. Now set the value of each new secret.')
    else onClose()
  }

  const remove = async () => {
    if (!opened) return
    const yes = await ask({
      title: `Remove ${opened.name}?`,
      body: 'Sessions that use this agent cannot start again with it.',
      yes: 'Remove',
      risk: true,
    })
    if (!yes) return
    const failed = await write(`Removed ${opened.name}`, () => send('DELETE', path(opened.name)), agents)
    if (failed) setError(failed)
    else onClose()
  }

  return (
    <>
      <Dialog title={opened ? `Agent ${opened.name}` : 'New agent'} onClose={onClose} width={640}>
        <form
          class="ag-form"
          onSubmit={(e) => {
            e.preventDefault()
            void save()
          }}
        >
          {!opened && (
            <Field label="Name">
              <TextInput value={d.name} required onInput={(e) => set({ name: e.currentTarget.value })} />
            </Field>
          )}
          <div class="ag-cols">
            <Field label="Program">
              <Select
                disabled={off}
                value={d.cli}
                options={options(
                  [
                    { value: '', label: 'Terminal only' },
                    ...clis.map((c) => ({ value: c.harness, label: c.name })),
                  ],
                  d.cli,
                )}
                onChange={(e) => set({ cli: e.currentTarget.value, account: '', effort: '', mode: '' })}
              />
            </Field>
            <Field label="Account">
              <Select
                disabled={off}
                value={d.account}
                options={options(
                  [
                    { value: '', label: 'Login of the machine' },
                    ...accountDefs.map((a) => ({ value: a.id, label: a.label ?? a.id })),
                  ],
                  d.account,
                )}
                onChange={(e) => set({ account: e.currentTarget.value })}
              />
            </Field>
            <Field label="Model" hint="Empty: the program chooses.">
              <TextInput
                value={d.model}
                list="ag-models"
                disabled={off}
                autocomplete="off"
                onInput={(e) => set({ model: e.currentTarget.value })}
              />
            </Field>
            <Field label="Effort">
              <Select
                disabled={off}
                value={d.effort}
                options={effortOptions(d.cli, d.effort)}
                onChange={(e) => set({ effort: e.currentTarget.value })}
              />
            </Field>
            <Field label="Mode">
              <Select
                disabled={off}
                value={d.mode}
                options={modeOptions(d.cli, d.mode)}
                onChange={(e) => set({ mode: e.currentTarget.value })}
              />
            </Field>
          </div>
          <datalist id="ag-models">
            {modelList.map((m) => (
              <option key={m.value} value={m.value}>
                {m.label}
              </option>
            ))}
          </datalist>
          <Field label="Extra flags" hint="One flag or value on each line.">
            <TextArea
              value={d.flags}
              rows={2}
              disabled={off}
              onInput={(e) => set({ flags: e.currentTarget.value })}
            />
          </Field>
          <Field label="Start command" hint="Empty: the command of the program. Set it for a wrapper.">
            <TextInput
              value={d.command}
              disabled={off}
              onInput={(e) => set({ command: e.currentTarget.value })}
            />
          </Field>
          <MachineChecks
            legend="Runs on"
            machines={machines}
            chosen={d.runsOn}
            onChange={(runsOn) => set({ runsOn })}
          />
          <EnvRows
            rows={d.env}
            onChange={(env) => set({ env })}
            secret={(key) => {
              if (!opened) return 'save first'
              return stored.some((s) => s.key === key) ? 'set' : 'not set'
            }}
            onSet={setSecretKey}
          />
          {opened && (
            <p class="s m">
              Changed {dateTime(String(opened.updatedAt))}
              {opened.updatedBy ? ` by ${opened.updatedBy}` : ''}
            </p>
          )}
          <FormError text={error} />
          {note && !error && (
            <p class="s" role="status">
              {note}
            </p>
          )}
          <div class="f end">
            {opened && (
              <>
                <Button kind="risk" disabled={off} onClick={() => void remove()}>
                  Remove
                </Button>
                <Button disabled={off} onClick={() => onOpen({ ...d, name: `${opened.name} copy` })}>
                  Duplicate
                </Button>
              </>
            )}
            <span class="grow" />
            <Button kind="ghost" onClick={onClose}>
              Cancel
            </Button>
            <Button type="submit" kind="main" disabled={off}>
              Save
            </Button>
          </div>
        </form>
      </Dialog>
      {secretKey && opened && (
        <SecretDialog
          title={`Value of ${secretKey}`}
          onSave={async (value) => {
            await send('PUT', secretPath({ agent: opened.name, key: secretKey }), { value })
            await secrets.reload()
          }}
          onClose={() => setSecretKey(undefined)}
        />
      )}
    </>
  )
}

// The record "*" holds the variables of all agents.
function AllEnv() {
  const all = useResource(
    path('*'),
    (signal) =>
      get<AgentView>(path('*'), { signal }).then(
        (v): { def?: AgentDef } => ({ def: v.def }),
        (err): { def?: AgentDef } => {
          if (err instanceof ApiError && err.status === 404) return {}
          throw err
        },
      ),
    ['state/store', 'state/group', 'state/feed'],
  )
  return (
    <Section title="Env for all agents">
      <Loaded of={all}>
        {({ def }) => <AllEnvForm key={String(def?.updatedAt)} opened={def} read={all} />}
      </Loaded>
    </Section>
  )
}

function AllEnvForm({ opened, read }: { opened: AgentDef | undefined; read: Resource<unknown> }) {
  // The form compares with the record that it opened, not with a later read.
  const [base] = useState(opened)
  const [rows, setRows] = useState(() => envDrafts(base?.env ?? []))
  const [error, setError] = useState<string>()
  const [secretKey, setSecretKey] = useState<string>()
  const secrets = useSecrets()
  const stored = ofAgent(secrets.data.value?.secrets ?? [], '*')

  const save = async () => {
    const env = envOf(rows)
    const body = { name: '*', env, ...(base && { updatedAt: base.updatedAt }) }
    const failed = await write(
      'Saved the env for all agents',
      async () => {
        await saveWhole({
          path: path('*'),
          opened: base,
          pick: (v) => (v as AgentView).def,
          body,
          taken: 'The env for all agents changed. Look again.',
        })
        for (const s of droppedSecrets(secretKeys(base), secretKeys(body), stored)) {
          await send('DELETE', secretPath(s))
        }
      },
      read,
      secrets,
    )
    setError(failed)
  }

  return (
    <form
      class="ag-form"
      onSubmit={(e) => {
        e.preventDefault()
        void save()
      }}
    >
      <EnvRows
        rows={rows}
        onChange={setRows}
        secret={(key) => {
          if (!base?.env.some((v) => v.secret && v.key === key)) return 'save first'
          return stored.some((s) => s.key === key) ? 'set' : 'not set'
        }}
        onSet={setSecretKey}
      />
      <FormError text={error} />
      <div class="f end">
        <Button type="submit" disabled={!canWrite.value}>
          Save env
        </Button>
      </div>
      {secretKey && (
        <SecretDialog
          title={`Value of ${secretKey}`}
          onSave={async (value) => {
            await send('PUT', secretPath({ agent: '*', key: secretKey }), { value })
            await secrets.reload()
          }}
          onClose={() => setSecretKey(undefined)}
        />
      )}
    </form>
  )
}

type DefaultsProps = {
  runtime: Record<string, string>
  agents: string[]
  set(key: string, value: string): void
}

const PROMPTS = [
  ['prompt', 'Prompt of a work session', '{url}, {group}, {key} and {title} take the values of the item.'],
  ['refinePrompt', 'Plan prompt', 'The prompt of a session that plans an item.'],
  ['snapPrompt', 'Snap basket prompt', 'The prompt of a session that starts from the basket.'],
] as const

function Defaults({ runtime, agents, set }: DefaultsProps) {
  const pick = (current: string, none: string): Opt[] =>
    options([{ value: '', label: none }, ...agents.map((a) => ({ value: a, label: a }))], current)
  return (
    <Section title="Defaults">
      <div class="fm">
        <PickRow
          label="Default agent"
          help="The model for workers and for new sessions."
          value={runtime.agent ?? ''}
          options={pick(runtime.agent ?? '', 'None')}
          onPick={(v) => set('agent', v)}
        />
        <PickRow
          label="Intake agent"
          value={runtime.intakeAgent ?? ''}
          options={pick(runtime.intakeAgent ?? '', 'The default agent')}
          onPick={(v) => set('intakeAgent', v)}
        />
      </div>
      {PROMPTS.map(([key, label, help]) => (
        <PromptRow
          key={key}
          label={label}
          help={help}
          value={runtime[key] ?? ''}
          onSave={(v) => set(key, v)}
        />
      ))}
    </Section>
  )
}

type Rights = Partial<Record<string, boolean>>
type AgentSettings = {
  ci?: Rights
  pr?: Rights
  aiMode?: string
  quietMinutes?: number
  questionNotice?: string
  enhanceVague?: boolean
  intakeScratch?: boolean
  intakePrompt?: string
  groomPrompt?: string
}

const RIGHTS = [
  ['ci', 'cancel', 'Cancel CI runs'],
  ['ci', 'approve', 'Approve CI runs'],
  ['pr', 'comment', 'Comment on pull requests'],
  ['pr', 'review', 'Review pull requests'],
  ['pr', 'merge', 'Merge pull requests'],
  ['pr', 'close', 'Close pull requests'],
  ['pr', 'deleteBranch', 'Delete branches'],
] as const

function Work({ value, set }: { value: AgentSettings; set(values: Record<string, unknown>): void }) {
  return (
    <>
      <Section title="Agent rights">
        <div class="fm">
          {RIGHTS.map(([group, key, label]) => (
            <SwitchRow
              key={label}
              label={label}
              checked={value[group]?.[key] ?? false}
              onChange={(on) => set({ [`${group}.${key}`]: on })}
            />
          ))}
        </div>
      </Section>
      <Section title="Intake and questions">
        <div class="fm">
          <SwitchRow
            label="Enhance vague items"
            checked={value.enhanceVague ?? false}
            onChange={(on) => set({ enhanceVague: on })}
          />
          <SwitchRow
            label="Enhance in a scratch worktree"
            checked={value.intakeScratch ?? false}
            onChange={(on) => set({ intakeScratch: on })}
          />
          <PickRow
            label="Tell me about a question"
            value={value.questionNotice ?? 'now'}
            options={options(
              [
                { value: 'now', label: 'At once' },
                { value: 'later', label: 'After 30 minutes' },
                { value: 'never', label: 'Never' },
              ],
              value.questionNotice ?? 'now',
            )}
            onPick={(v) => set({ questionNotice: v })}
          />
          <PickRow
            label="AI checks on quiet sessions"
            help="OverSire reads a session with no new output and tells what it waits for."
            value={value.aiMode ?? 'off'}
            options={options(
              [
                { value: 'off', label: 'Off' },
                { value: 'ask', label: 'Ask me' },
                { value: 'auto', label: 'Automatic' },
              ],
              value.aiMode ?? 'off',
            )}
            onPick={(v) => set({ aiMode: v })}
          />
          <TextRow
            label="Quiet after (minutes)"
            type="number"
            value={String(value.quietMinutes ?? '')}
            onSave={(v) => {
              if (Number(v) > 0) set({ quietMinutes: Math.round(Number(v)) })
            }}
          />
        </div>
        <PromptRow
          label="Enhance prompt"
          value={value.intakePrompt ?? ''}
          onSave={(v) => set({ intakePrompt: v })}
          onReset={() => set({ intakePrompt: null })}
        />
        <PromptRow
          label="Groom prompt"
          help="{{kind}}, {{key}}, {{title}}, {{url}} and {{text}} take the values of the item."
          value={value.groomPrompt ?? ''}
          onSave={(v) => set({ groomPrompt: v })}
          onReset={() => set({ groomPrompt: null })}
        />
      </Section>
    </>
  )
}

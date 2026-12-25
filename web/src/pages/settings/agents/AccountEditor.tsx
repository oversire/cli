// The form of one account. The secrets go only to the secret store of the home machine.
import type { ComponentChildren } from 'preact'
import { useState } from 'preact/hooks'
import { get, send } from '../../../api/client'
import { type Resource, useResource } from '../../../api/resource'
import { canWrite } from '../../../api/session'
import type { AgentAccountCheck, AgentAccountsPage, AgentAccountView } from '../../../api/wire/agent-account'
import type { AgentModel, AgentModels } from '../../../api/wire/daemon'
import type { AgentAccountDef, AgentAccountLogin, AgentProvider } from '../../../api/wire/store'
import { ask } from '../../../ui/ask'
import { Button } from '../../../ui/Button'
import { Dialog } from '../../../ui/Dialog'
import { Field } from '../../../ui/Field'
import { Select } from '../../../ui/Select'
import { TextInput } from '../../../ui/TextInput'
import { toast } from '../../../ui/toast'
import { SecretDialog } from '../frame/SecretDialog'
import { saveWhole, useAction, useMachines, write } from './api'
import {
  type AccountDraft,
  accountBody,
  accountDraft,
  accountID,
  dateTime,
  droppedSecrets,
  LOGIN_WORDS,
  MODEL_ALIASES,
  options,
  providerOptions,
  secretKeyFor,
  secretKeys,
} from './model'
import { EnvRows, FormError, MachineChecks } from './parts'

const path = (id: string) => `/v1/agent-accounts/${encodeURIComponent(id)}` as const

const secretPath = (account: string, key: string) =>
  `/v1/agent-secrets/account/${encodeURIComponent(account)}/${encodeURIComponent(key)}` as const

type Props = {
  id?: string // absent: a new account
  draft: AccountDraft
  page: Resource<AgentAccountsPage>
  onClose(): void
}

export function AccountEditor({ id, draft, page, onClose }: Props) {
  // The record that the form opened with. A save compares with it.
  const [view, setView] = useState<AgentAccountView | undefined>(() =>
    page.data.peek()?.defined?.find((a) => a.def.id === id),
  )
  const opened: AgentAccountDef | undefined = view?.def
  const [d, setDraft] = useState(draft)
  const [error, setError] = useState<string>()
  const [note, setNote] = useState<string>()
  const [secretKey, setSecretKey] = useState<string>()
  const clis = useAction<{ harness: string; name: string }[]>('ai.clis')
  const machines = useMachines()
  const models = useResource(
    `agent-models:${d.harness}`,
    (signal) => get<AgentModels>(`/v1/agents/${encodeURIComponent(d.harness)}/models`, { signal }),
    [],
  )
  const off = !canWrite.value
  const set = (part: Partial<AccountDraft>) => setDraft((old) => ({ ...old, ...part }))
  // The secrets of the account that the page reads again after a set.
  const stored = page.data.value?.defined?.find((a) => a.def.id === opened?.id)?.secrets ?? []
  const state = (key: string) => {
    if (!opened || !secretKeys(opened).includes(key)) return 'save first' as const
    return stored.some((s) => s.key === key) ? ('set' as const) : ('not set' as const)
  }
  const newID = accountID(d, opened)
  const envKey = d.secretKey.trim() || secretKeyFor(d.harness, d.login, d.provider)
  const cloud = d.provider === 'bedrock' || d.provider === 'vertex'

  const save = async () => {
    const body = accountBody(d, opened)
    if (!body.id) return setError('The name needs a letter or a digit.')
    const failed = await write(
      `Saved ${d.name || body.id}`,
      async () => {
        await saveWhole({
          path: path(body.id),
          opened,
          pick: (v) => (v as AgentAccountView).def,
          body,
          taken: `An account with the id ${body.id} is in this list. Use another name.`,
        })
        for (const s of droppedSecrets(secretKeys(opened), secretKeys(body), stored)) {
          await send('DELETE', secretPath(body.id, s.key))
        }
      },
      page,
    )
    if (failed) return setError(failed)
    // A new secret has no value yet: the form stays open for it.
    const saved = page.data.peek()?.defined?.find((a) => a.def.id === body.id)
    const before = secretKeys(opened)
    const missing = secretKeys(saved?.def).some(
      (k) => !before.includes(k) && !saved?.secrets.some((s) => s.key === k),
    )
    if (saved && missing) {
      setView(saved)
      setDraft(accountDraft(saved.def))
      setError(undefined)
      // The toast is under the dialog, so the form tells that the save worked.
      setNote('Saved. Now set the secret.')
    } else onClose()
  }

  const check = async () => {
    if (!opened) return
    try {
      const r = await send<AgentAccountCheck>('POST', `${path(opened.id)}/check`, {})
      toast(
        r.ok
          ? { title: `The login works on ${r.machine}`, state: 'pass' }
          : {
              title: `The login failed on ${r.machine}`,
              body: r.error?.message ?? r.error?.code ?? '',
              state: 'fail',
            },
      )
    } catch (err) {
      setError((err as Error).message)
    }
  }

  const remove = async () => {
    if (!opened) return
    const yes = await ask({
      title: `Remove ${opened.label ?? opened.id}?`,
      body: 'Its secrets go away too. The daemon refuses when an agent uses it.',
      yes: 'Remove',
      risk: true,
    })
    if (!yes) return
    const failed = await write('Removed the account', () => send('DELETE', path(opened.id)), page)
    if (failed) setError(failed)
    else onClose()
  }

  const text = (key: 'name' | 'baseUrl' | 'region' | 'secretKey') => ({
    value: d[key],
    disabled: off,
    autocomplete: 'off',
    onInput: (e: { currentTarget: HTMLInputElement }) => set({ [key]: e.currentTarget.value }),
  })

  return (
    <>
      <Dialog
        title={opened ? `Account ${opened.label ?? opened.id}` : 'New account'}
        onClose={onClose}
        width={640}
      >
        <form
          class="ag-form"
          onSubmit={(e) => {
            e.preventDefault()
            void save()
          }}
        >
          <Field label="Name" hint={newID ? `Id: ${newID}` : 'For example: Work'}>
            <TextInput {...text('name')} required />
          </Field>
          <div class="ag-cols">
            <Field label="Program">
              <Select
                disabled={off || !!opened}
                value={d.harness}
                options={options(
                  (clis.data.value ?? []).map((c) => ({ value: c.harness, label: c.name })),
                  d.harness,
                )}
                onChange={(e) =>
                  set({
                    harness: e.currentTarget.value,
                    provider: e.currentTarget.value === 'codex' ? 'openai' : 'anthropic',
                  })
                }
              />
            </Field>
            <Field label="Provider">
              <Select
                disabled={off}
                value={d.provider}
                options={providerOptions(d.harness, d.provider)}
                onChange={(e) => set({ provider: e.currentTarget.value as AgentProvider })}
              />
            </Field>
            <Field label="Login">
              <Select
                disabled={off}
                value={d.login}
                options={Object.entries(LOGIN_WORDS).map(([value, label]) => ({ value, label }))}
                onChange={(e) => set({ login: e.currentTarget.value as AgentAccountLogin })}
              />
            </Field>
          </div>
          <Field label="Base URL" hint="Empty: the address of the provider.">
            <TextInput {...text('baseUrl')} type="url" />
          </Field>
          {cloud && (
            <Field label="Region">
              <TextInput {...text('region')} />
            </Field>
          )}
          {d.login !== 'subscription' && (
            <Secret
              field={
                <TextInput
                  {...text('secretKey')}
                  placeholder={secretKeyFor(d.harness, d.login, d.provider)}
                />
              }
              envKey={envKey}
              state={state(envKey)}
              onSet={setSecretKey}
            />
          )}
          <Models draft={d} models={models.data.value?.models ?? []} onChange={(m) => set({ models: m })} />
          <EnvRows rows={d.env} onChange={(env) => set({ env })} secret={state} onSet={setSecretKey} />
          <MachineChecks
            legend="Machines"
            machines={machines}
            chosen={d.machines}
            onChange={(chosen) => set({ machines: chosen })}
          />
          {view && <Preview view={view} />}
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
                <Button disabled={off} onClick={() => void check()}>
                  Check login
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
            await send('PUT', secretPath(opened.id, secretKey), { value })
            await page.reload()
          }}
          onClose={() => setSecretKey(undefined)}
        />
      )}
    </>
  )
}

const SECRET_WORDS = { set: 'Set', 'not set': 'Not set', 'save first': 'Save first, then set the value' }

type SecretProps = {
  field: ComponentChildren // the input of the variable name
  envKey: string
  state: keyof typeof SECRET_WORDS
  onSet(key: string): void
}

function Secret({ field, envKey, state, onSet }: SecretProps) {
  return (
    <>
      <Field label="Variable of the secret" hint="The program reads the secret from this variable.">
        {field}
      </Field>
      <p class="f ag-wrap">
        <b>Secret</b>
        <span class="s m">{envKey ? SECRET_WORDS[state] : 'Name the variable first.'}</span>
        {envKey && state !== 'save first' && (
          <Button small disabled={!canWrite.value} onClick={() => onSet(envKey)}>
            {state === 'set' ? 'Replace secret' : 'Set secret'}
          </Button>
        )}
      </p>
    </>
  )
}

type ModelsProps = {
  draft: AccountDraft
  models: AgentModel[]
  onChange(models: Record<string, string>): void
}

// Which model of the provider each alias of the program means.
function Models({ draft, models, onChange }: ModelsProps) {
  const aliases = draft.harness === 'claude' ? MODEL_ALIASES : ['default']
  return (
    <fieldset class="ag-env" disabled={!canWrite.value}>
      <legend>Models</legend>
      <div class="ag-cols">
        {aliases.map((alias) => (
          <Field key={alias} label={alias === 'default' ? 'Default model' : `Model for ${alias}`}>
            <TextInput
              value={draft.models[alias] ?? ''}
              list="ag-account-models"
              autocomplete="off"
              onInput={(e) => onChange({ ...draft.models, [alias]: e.currentTarget.value })}
            />
          </Field>
        ))}
      </div>
      <datalist id="ag-account-models">
        {models.map((m) => (
          <option key={m.id} value={m.id}>
            {m.name ?? m.id}
          </option>
        ))}
      </datalist>
    </fieldset>
  )
}

// The env of a session of this account, and who changed the account last. A secret has no value.
function Preview({ view }: { view: AgentAccountView }) {
  const { updatedAt, updatedBy } = view.def
  const lines = view.env.map((v) => `${v.key}=${v.secret ? `(secret, from ${v.from})` : (v.value ?? '')}`)
  return (
    <>
      {lines.length > 0 && (
        <div>
          <b>Env that a session gets</b>
          <pre class="ag-pre">{lines.join('\n')}</pre>
        </div>
      )}
      <p class="s m">
        Changed {dateTime(String(updatedAt))}
        {updatedBy ? ` by ${updatedBy}` : ''}
      </p>
    </>
  )
}

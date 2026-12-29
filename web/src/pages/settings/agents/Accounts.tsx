// The page Accounts: the limits, the accounts, their prices, the pacing and the import of wrapper scripts.
import { useState } from 'preact/hooks'
import { get, send } from '../../../api/client'
import type { Resource } from '../../../api/resource'
import { canWrite } from '../../../api/session'
import type {
  AgentAccount,
  AgentAccountsPage,
  AgentLimitWindow,
  AgentLimitWindowKey,
} from '../../../api/wire/agent-account'
import { Bar } from '../../../ui/Bar'
import { Button } from '../../../ui/Button'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { StatusGlyph, type StatusKind } from '../../../ui/StatusGlyph'
import { AccountEditor } from './AccountEditor'
import { AccountPrices } from './AccountPrices'
import { act, useGet } from './api'
import { ImportScripts } from './Import'
import { type AccountDraft, accountDraft, dateTime, options } from './model'
import { Pacing } from './Pacing'
import { Item, List, PickRow } from './parts'

type Editing = { id?: string; draft: AccountDraft; round: number }

export function Accounts() {
  const page = useGet<AgentAccountsPage>('/v1/agent-accounts')
  const [editing, setEditing] = useState<Editing>()
  const open = (draft: AccountDraft, id?: string) =>
    setEditing((e) => ({ draft, round: (e?.round ?? 0) + 1, ...(id && { id }) }))
  const off = !canWrite.value
  const defined = page.data.value?.defined ?? []
  return (
    <>
      <Limits page={page} onSaveAs={open} />
      <Section
        title="Accounts"
        {...(page.data.value && { count: defined.length })}
        end={
          <Button small icon="plus" disabled={off} onClick={() => open(accountDraft())}>
            New account
          </Button>
        }
      >
        <Loaded
          of={page}
          empty={(d) =>
            d.defined?.length ? undefined : 'No account yet. A program then uses the login of each machine.'
          }
        >
          {(d) => (
            <List label="Accounts" cols="accts">
              {(d.defined ?? []).map((a) => (
                <Item
                  key={a.def.id}
                  title={<b>{a.def.label ?? a.def.id}</b>}
                  sub={[a.def.id, a.def.provider, a.agents.length ? `used by ${a.agents.join(', ')}` : '']
                    .filter(Boolean)
                    .join(' · ')}
                >
                  <Button
                    small
                    aria-label={`Edit ${a.def.label ?? a.def.id}`}
                    onClick={() => open(accountDraft(a.def), a.def.id)}
                  >
                    Edit
                  </Button>
                </Item>
              ))}
            </List>
          )}
        </Loaded>
        {editing && (
          <AccountEditor key={editing.round} {...editing} page={page} onClose={() => setEditing(undefined)} />
        )}
      </Section>
      <AccountPrices />
      <Pacing />
      <Levels page={page} />
      <ImportScripts accounts={page} />
    </>
  )
}

const WINDOWS: Record<AgentLimitWindowKey, string> = {
  five_hour: '5 hours',
  daily: 'Day',
  weekly: 'Week',
  monthly: 'Month',
  custom: 'Window',
}
const LEVELS: Partial<Record<string, { state: StatusKind; word: string }>> = {
  warn: { state: 'warn', word: 'near the limit' },
  high: { state: 'warn', word: 'high' },
  reached: { state: 'fail', word: 'at the limit' },
}

const windowRef = (w: AgentLimitWindow) => (w.scope ? `${w.key}/${w.scope}` : w.key)

type LimitsProps = { page: Resource<AgentAccountsPage>; onSaveAs(draft: AccountDraft): void }

function Limits({ page, onSaveAs }: LimitsProps) {
  const [busy, setBusy] = useState(false)
  const off = !canWrite.value
  const data = page.data.value
  const names = new Map((data?.defined ?? []).map((a) => [a.def.id, a.def.label ?? a.def.id]))
  const warned = data?.accounts.some((a) => a.limits?.windows.some((w) => LEVELS[w.level]))
  const ack = (body: object) => void act('', () => send('POST', '/v1/agent-accounts/ack', body), page)
  const refresh = async () => {
    setBusy(true)
    await act('', () => get('/v1/agent-accounts', { query: { refresh: 1 } }), page)
    setBusy(false)
  }
  const saveAs = (a: AgentAccount) => {
    const provider = a.harness === 'codex' ? 'openai' : 'anthropic'
    const login = a.login === 'token' ? 'oauth' : a.login === 'api_key' ? 'api_key' : 'subscription'
    onSaveAs({ ...accountDraft(), harness: a.harness, provider, login, name: a.plan ?? '' })
  }
  return (
    <Section
      title="Limits"
      end={
        <>
          {warned && (
            <Button small disabled={off} onClick={() => ack({})}>
              Acknowledge all
            </Button>
          )}
          <Button small disabled={busy} onClick={() => void refresh()}>
            {busy ? 'Reading' : 'Read again'}
          </Button>
        </>
      }
    >
      <Loaded
        of={page}
        empty={(d) => (d.accounts.length ? undefined : 'No machine gave the limits of an account yet.')}
      >
        {(d) => (
          <List label="Limits of the accounts" cols="accts">
            {d.accounts.map((a) => (
              <li key={a.id} class="row tall ag-row">
                <div class="two">
                  <div class="f ag-wrap">
                    <b>{(a.defined && names.get(a.defined)) ?? `${a.harness} ${a.plan ?? ''}`}</b>
                    <span class="s m">{a.machines.join(', ')}</span>
                  </div>
                  {a.error && <p class="s m">{a.error.message ?? a.error.code}</p>}
                  {a.limits?.windows.map((w) => (
                    <Window
                      key={windowRef(w)}
                      account={a.id}
                      window={w}
                      acked={d.acks.some(
                        (k) => k.account === a.id && k.window === windowRef(w) && k.level === w.level,
                      )}
                      onAck={ack}
                    />
                  ))}
                </div>
                {!a.defined && (
                  <span class="act">
                    <Button small disabled={off} onClick={() => saveAs(a)}>
                      Save as an account
                    </Button>
                  </span>
                )}
              </li>
            ))}
          </List>
        )}
      </Loaded>
    </Section>
  )
}

type WindowProps = {
  account: string
  window: AgentLimitWindow
  acked: boolean
  onAck(body: object): void
}

function Window({ account, window: w, acked, onAck }: WindowProps) {
  const level = LEVELS[w.level]
  const resets = w.resetsAt ? `resets ${dateTime(String(w.resetsAt))}` : ''
  const when = [level?.word, resets].filter(Boolean).join(', ')
  const name = [WINDOWS[w.key], w.scope].filter(Boolean).join(' ')
  const used = `${Math.round(w.usedPercent)}% used`
  const target = { account, window: windowRef(w) }
  return (
    <div class="ag-limit s">
      <span>{name}</span>
      <Bar
        label={`${name}: ${used}`}
        parts={[{ percent: w.usedPercent, ...(level && { state: level.state }) }]}
      />
      <span class="f">
        {level && <StatusGlyph state={level.state} />}
        {used}
      </span>
      <span class="when f ag-wrap m">
        {when.charAt(0).toUpperCase() + when.slice(1)}
        {level && (
          <Button
            small
            kind="ghost"
            disabled={!canWrite.value}
            aria-label={`${acked ? 'Undo the acknowledge of' : 'Acknowledge'} ${name}`}
            onClick={() => onAck({ ...target, ...(acked && { undo: true }) })}
          >
            {acked ? 'Acknowledged. Undo' : 'Acknowledge'}
          </Button>
        )}
      </span>
    </div>
  )
}

const percents = (values: number[], current: number) =>
  options(
    values.map((v) => ({ value: String(v), label: `${v}%` })),
    String(current),
  )

function Levels({ page }: { page: Resource<AgentAccountsPage> }) {
  return (
    <Section title="Limit levels">
      <Loaded of={page}>
        {({ levels }) => {
          const save = (part: object) =>
            void act(
              'Saved the limit levels',
              () => send('PUT', '/v1/agent-accounts/levels', { ...levels, via: undefined, ...part }),
              page,
            )
          return (
            <div class="fm">
              <PickRow
                label="Warn at"
                help="A notice tells that an account is near its limit."
                value={String(levels.warnAt)}
                options={percents([60, 70, 80], levels.warnAt)}
                onPick={(v) => save({ warnAt: Number(v) })}
              />
              <PickRow
                label="High at"
                value={String(levels.highAt)}
                options={percents([85, 90, 95], levels.highAt)}
                onPick={(v) => save({ highAt: Number(v) })}
              />
            </div>
          )
        }}
      </Loaded>
    </Section>
  )
}

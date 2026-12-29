// The settings of the machine that serves the page: tests, agent hooks. And the live terminal of each machine.

import { useState } from 'preact/hooks'
import { get, send } from '../../../api/client'
import { useResource } from '../../../api/resource'
import { canWrite, session } from '../../../api/session'
import type { DaemonRuntime, DaemonRuntimesPage, HarnessHooks, HookSettings } from '../../../api/wire/daemon'
import type { VerifyMachineSettings, VerifyPlace, VerifyPlacement } from '../../../api/wire/verify-run'
import { ask } from '../../../ui/ask'
import { Button } from '../../../ui/Button'
import { IconButton } from '../../../ui/IconButton'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { Select } from '../../../ui/Select'
import { Status, type StatusKind } from '../../../ui/Status'
import { Switch } from '../../../ui/Switch'
import { toast } from '../../../ui/toast'
import { changedOn } from '../frame/book'
import { SecretDialog } from '../frame/SecretDialog'
import { SettingRow } from '../frame/SettingRow'
import { write } from './api'
import { Line, Lines } from './Line'
import { useGroup } from './Machines'
import { move, runtimeState, testOrder } from './model'

const PLACES: { value: VerifyPlace; label: string }[] = [
  { value: 'heavy', label: 'Heavy runs' },
  { value: 'all', label: 'All runs' },
  { value: 'none', label: 'No runs' },
]

const SLOTS = Array.from({ length: 32 }, (_, i) => ({ value: String(i + 1), label: String(i + 1) }))

export function Tests() {
  const group = useGroup()
  const slots = useResource(
    'machines:slots',
    (signal) => get<VerifyMachineSettings>('/v1/verify/machine', { signal }),
    ['state/store'],
  )
  const placement = useResource(
    'machines:placement',
    (signal) => get<VerifyPlacement>('/v1/verify/placement', { signal }),
    ['state/verify', 'state/store'],
  )
  const here = session.value?.machine ?? 'this machine'
  const setMachine = async (value: VerifyMachineSettings) => {
    await write(() => send('PUT', '/v1/verify/machine', value), `Tests of ${here} saved`)
    await slots.reload()
  }
  // The object is sent whole: a change of a different person must not get lost.
  const place = async (opened: VerifyPlacement, change: Partial<VerifyPlacement>) => {
    await write(async () => {
      const now = await get<VerifyPlacement>('/v1/verify/placement')
      if (now.updatedAt !== opened.updatedAt) {
        toast({ title: changedOn(session.value?.home ?? ''), state: 'warn' })
        return
      }
      await send('PUT', '/v1/verify/placement', { ...now, ...change })
      toast({ title: 'Order of the tests saved', state: 'pass' })
    })
    await placement.reload()
  }
  return (
    <Section title={`Tests on ${here}`}>
      <Loaded of={slots}>
        {(v) => (
          <div class="fm">
            <SettingRow label="Test slots" help="Tests that run at the same time.">
              {(control) => (
                <Select
                  {...control}
                  value={String(v.slots)}
                  options={SLOTS}
                  onChange={(e) => void setMachine({ ...v, slots: Number(e.currentTarget.value) })}
                />
              )}
            </SettingRow>
            <Switch
              label="Take test runs of other machines"
              checked={v.takeRemote}
              disabled={!canWrite.value}
              onChange={(takeRemote) => void setMachine({ ...v, takeRemote })}
            />
          </div>
        )}
      </Loaded>
      <Loaded of={placement}>
        {(p) => {
          const order = testOrder(
            p.order,
            (group.data.value?.members ?? []).map((m) => m.machine),
          )
          return (
            <div class="fm">
              <SettingRow label="Send runs to other machines" help="Which test runs can leave their machine.">
                {(control) => (
                  <Select
                    {...control}
                    value={p.place}
                    options={PLACES}
                    onChange={(e) => void place(p, { place: e.currentTarget.value as VerifyPlace })}
                  />
                )}
              </SettingRow>
              <h3>Order of the machines</h3>
              <p class="s m">The first free machine gets the next run.</p>
              <Lines label="Order of the machines">
                {order.map((machine, i) => (
                  <Line key={machine} title={`${i + 1}. ${machine}`}>
                    <IconButton
                      small
                      icon="up"
                      label={`Move ${machine} up`}
                      disabled={!canWrite.value || i === 0}
                      onClick={() => void place(p, { order: move(order, i, -1) })}
                    />
                    <IconButton
                      small
                      icon="down"
                      label={`Move ${machine} down`}
                      disabled={!canWrite.value || i === order.length - 1}
                      onClick={() => void place(p, { order: move(order, i, 1) })}
                    />
                  </Line>
                ))}
              </Lines>
            </div>
          )
        }}
      </Loaded>
    </Section>
  )
}

const HARNESSES: Record<string, string> = {
  claude: 'Claude Code',
  codex: 'Codex',
  opencode: 'OpenCode',
  pi: 'pi',
  copilot: 'Copilot',
  cursor: 'Cursor',
  gemini: 'Gemini',
}

const HOOKS: Record<HarnessHooks['hooks'], { state: StatusKind; word: string; note: string }> = {
  installed: { state: 'pass', word: 'Installed', note: 'The daemon sees each turn and question at once.' },
  untrusted: { state: 'warn', word: 'Not trusted', note: 'Open the program and approve the new hooks once.' },
  outdated: { state: 'warn', word: 'Old', note: 'Install again to get the new hook entries.' },
  missing: { state: 'idle', word: 'Not installed', note: 'The daemon sees the state of Orca only.' },
  unsupported: { state: 'stop', word: 'No hooks', note: 'This program has no hooks.' },
}

const PROBLEMS: Record<string, string> = {
  exeMissing: 'The hooks call a program that is missing. Install again.',
  stale: 'No hook call for 15 minutes while sessions ran.',
  removed: 'You removed these hooks. OverSire does not add them again.',
}

export function Hooks() {
  const hooks = useResource(
    'machines:hooks',
    (signal) => get<HarnessHooks[]>('/v1/hooks/install', { signal }),
    [],
  )
  const settings = useResource(
    'machines:hook-settings',
    (signal) => get<HookSettings>('/v1/hooks/settings', { signal }),
    [],
  )
  const here = session.value?.machine ?? 'this machine'
  const change = async (method: 'POST' | 'DELETE', name: string) => {
    await write(
      () => send(method, '/v1/hooks/install', { harnesses: [name] }),
      method === 'POST' ? 'Hooks installed' : 'Hooks removed',
    )
    await hooks.reload()
  }
  const set = async (value: HookSettings) => {
    await write(() => send('PUT', '/v1/hooks/settings', value), `Hooks of ${here} saved`)
    await settings.reload()
  }
  return (
    <Section title={`Agent hooks on ${here}`}>
      <Loaded of={hooks}>
        {(list) => (
          <Lines label="Agent hooks">
            {list.map((h) => {
              const title = HARNESSES[h.name] ?? h.name
              const install = h.hooks === 'missing' || h.hooks === 'outdated' || h.problem === 'exeMissing'
              return (
                <Line key={h.name} title={title} sub={PROBLEMS[h.problem ?? ''] ?? HOOKS[h.hooks].note}>
                  <Status state={h.problem ? 'warn' : HOOKS[h.hooks].state}>{HOOKS[h.hooks].word}</Status>
                  {canWrite.value && h.hooks !== 'unsupported' && (
                    <Button
                      small
                      aria-label={`${install ? 'Install' : 'Remove'} the hooks of ${title}`}
                      onClick={() => void change(install ? 'POST' : 'DELETE', h.name)}
                    >
                      {install ? 'Install' : 'Remove'}
                    </Button>
                  )}
                </Line>
              )
            })}
          </Lines>
        )}
      </Loaded>
      <Loaded of={settings}>
        {(v) => (
          <div class="fm">
            <div>
              <Switch
                label="Send tests to Verify"
                checked={v.verifyRedirect ?? true}
                disabled={!canWrite.value}
                onChange={(verifyRedirect) => void set({ ...v, verifyRedirect })}
              />
              <p class="s m">
                Test commands of agents go to oversire verify. Runs wait in one queue and share results.
              </p>
            </div>
            <div>
              <Switch
                label="Send CI polls to OverSire"
                checked={v.ciRedirect}
                disabled={!canWrite.value}
                onChange={(ciRedirect) => void set({ ...v, ciRedirect })}
              />
              <p class="s m">CI reads of agents go to oversire ci. This saves the GitHub quota.</p>
            </div>
          </div>
        )}
      </Loaded>
    </Section>
  )
}

export function Terminals() {
  const group = useGroup()
  const members = group.data.value?.members.map((m) => m.machine) ?? []
  return (
    <Section title="Live terminal">
      <p class="s m">
        With a paired runtime, the page of a session has color and keys. Else it shows text only.
      </p>
      {members.map((m) => (
        <Runtimes key={m} machine={m} />
      ))}
    </Section>
  )
}

function Runtimes({ machine }: { machine: string }) {
  const query = machine === session.value?.machine ? {} : { machine }
  const runtimes = useResource(
    `machines:runtimes:${machine}`,
    (signal) => get<DaemonRuntimesPage>('/v1/runtimes', { query, signal }),
    ['state/group'],
  )
  const [pairing, setPairing] = useState<DaemonRuntime>()
  const path = (id: string, verb: 'pair' | 'retry'): `/v1/${string}` =>
    `/v1/runtimes/${encodeURIComponent(id)}/${verb}`
  const retry = async (r: DaemonRuntime) => {
    await write(() => send('POST', path(r.id, 'retry'), {}, { query }), `${r.name} connects again`)
    await runtimes.reload()
  }
  const unpair = async (r: DaemonRuntime) => {
    const yes = await ask({
      title: `Unpair ${r.name} on ${machine}?`,
      body: 'The session view goes back to text only. The daemon forgets the link.',
      yes: 'Unpair',
    })
    if (!yes) return
    await write(() => send('DELETE', path(r.id, 'pair'), undefined, { query }), `${r.name} is unpaired`)
    await runtimes.reload()
  }
  return (
    <Loaded of={runtimes}>
      {(page) => (
        <>
          <Lines label={`Runtimes on ${machine}`} cols="rt">
            {page.runtimes.map((r) => (
              <RuntimeLine
                key={r.id}
                runtime={r}
                machine={machine}
                onPair={() => setPairing(r)}
                onRetry={() => void retry(r)}
                onUnpair={() => void unpair(r)}
              />
            ))}
          </Lines>
          {pairing && (
            <SecretDialog
              title={`Pairing link of ${pairing.name} on ${machine}`}
              help={`Paste the orca://pair link. It goes to the secret store of ${machine}.`}
              onSave={async (link) => {
                await send('POST', path(pairing.id, 'pair'), { link }, { query })
                await runtimes.reload()
              }}
              onClose={() => setPairing(undefined)}
            />
          )}
        </>
      )}
    </Loaded>
  )
}

type RuntimeProps = {
  runtime: DaemonRuntime
  machine: string
  onPair(): void
  onRetry(): void
  onUnpair(): void
}

function RuntimeLine({ runtime: r, machine, onPair, onRetry, onUnpair }: RuntimeProps) {
  const { state, word } = runtimeState(r)
  return (
    <Line
      title={`${r.name} on ${machine}`}
      sub={r.stream?.reason ?? r.error}
      cells={[
        r.version,
        <span class="fact">
          <Status state={state}>{word}</Status>
        </span>,
      ]}
    >
      {canWrite.value && r.stream?.pairable && (
        <>
          <Button small onClick={onPair}>
            {r.stream.paired ? 'Pair again' : 'Pair'}
          </Button>
          {r.stream.paired && (
            <>
              <Button small onClick={onRetry}>
                Retry
              </Button>
              <Button small onClick={onUnpair}>
                Unpair
              </Button>
            </>
          )}
        </>
      )}
    </Line>
  )
}

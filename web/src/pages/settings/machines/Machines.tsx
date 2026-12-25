// The machines of the group: the join requests, the roster, how to add one, and the apps and command lines.
import { useState } from 'preact/hooks'
import { get, send } from '../../../api/client'
import { useResource } from '../../../api/resource'
import { session } from '../../../api/session'
import type { DaemonInfo, Group, GroupInvite, JoinPending } from '../../../api/wire/daemon'
import type { VerifyMachines } from '../../../api/wire/verify-run'
import { navigate } from '../../../shell/router'
import { ask } from '../../../ui/ask'
import { Button } from '../../../ui/Button'
import { Dialog } from '../../../ui/Dialog'
import { Field } from '../../../ui/Field'
import { IconButton } from '../../../ui/IconButton'
import { Loaded } from '../../../ui/Loaded'
import { Menu } from '../../../ui/Menu'
import { Section } from '../../../ui/Section'
import { Select } from '../../../ui/Select'
import { Slots } from '../../../ui/Slots'
import { Status } from '../../../ui/Status'
import { Tag } from '../../../ui/Tag'
import { TextInput } from '../../../ui/TextInput'
import { toast } from '../../../ui/toast'
import { HomeOnly } from '../frame/HomeOnly'
import { SettingRow } from '../frame/SettingRow'
import { SettingsBody, useSettings } from '../frame/useSettings'
import { write } from './api'
import { Command, Line, Lines } from './Line'
import { ago, canHome, type MachineRow, machineRows, onlineText, recoverCommand } from './model'

export const useGroup = () =>
  useResource('machines:group', (signal) => get<Group>('/v1/group', { query: { devices: 'all' }, signal }), {
    group: true,
    lease: true,
  })

const post = (path: `/v1/${string}`, body: object = {}) => send<unknown>('POST', path, body)
const at = (machine: string) => encodeURIComponent(machine)

type Pending = { request: string; machine: string; host: string; kind: string; confirm: string }

// Only a browser on this machine reads the requests.
export function JoinRequests() {
  const requests = useResource(
    'machines:requests',
    (signal) => get<Pending[] | null>('/v1/group/requests', { signal }),
    { joinRequest: true, joinResult: true, group: true },
  )
  const decide = async (p: Pending, verb: 'approve' | 'deny') => {
    await write(
      () => post(`/v1/group/requests/${at(p.request)}/${verb}`),
      verb === 'approve' ? `${p.machine} joined the group` : `${p.machine} is denied`,
    )
    await requests.reload()
  }
  return (
    <>
      {(requests.data.value ?? []).map((p) => (
        <div key={p.request} class="note" role="status">
          <Status state="you">Join request</Status>
          <span class="txt">
            {p.machine} ({p.host}) asks to join. Approve it only when it shows the code <b>{p.confirm}</b>.
          </span>
          <Button kind="main" small onClick={() => void decide(p, 'approve')}>
            Approve
          </Button>
          <Button small onClick={() => void decide(p, 'deny')}>
            Deny
          </Button>
        </div>
      ))}
    </>
  )
}

async function update(row: MachineRow) {
  const path = row.here ? '/v1/update' : (`/v1/update?machine=${at(row.name)}` as const)
  await write(() => post(path), `The update check starts on ${row.name}`)
}

export function MachineList() {
  const group = useGroup()
  const loads = useResource(
    'machines:loads',
    (signal) => get<VerifyMachines>('/v1/verify/machines', { signal }),
    { group: true, verify: true },
  )
  const [dialog, setDialog] = useState<'add' | 'join'>()
  const here = session.value?.machine ?? ''
  return (
    <Loaded of={group}>
      {(g) => {
        const rows = machineRows(g, loads.data.value?.machines ?? [], here)
        const old = rows.filter((r) => r.behind)
        const lost = recoverCommand(rows, here, Date.now())
        return (
          <>
            {old.length > 0 && (
              <div class="note">
                <Status state="warn">Different versions</Status>
                <span class="txt">
                  {old.map((r) => `${r.name} runs ${r.version}`).join(', ')}. The home runs{' '}
                  {rows.find((r) => r.home)?.version}.
                </span>
                {session.value?.access === 'full' && (
                  <Button small onClick={() => void Promise.all(old.filter((r) => r.online).map(update))}>
                    Update all
                  </Button>
                )}
              </div>
            )}
            {lost && (
              <div class="note">
                <Status state="warn">The home is offline</Status>
                <span class="txt">If it is lost, run this on {here}.</span>
                <Command text={lost} />
              </div>
            )}
            <Section
              title="My machines"
              count={rows.length}
              end={
                <HomeOnly>
                  {rows.length === 1 && (
                    <Button small onClick={() => setDialog('join')}>
                      Join a group
                    </Button>
                  )}
                  <Button small icon="plus" onClick={() => setDialog('add')}>
                    Add a machine
                  </Button>
                </HomeOnly>
              }
            >
              <Lines label="My machines">
                {rows.map((r) => (
                  <Machine key={r.name} row={r} group={g.name} />
                ))}
              </Lines>
              <p class="s m">The home machine keeps the shared state and runs the automations.</p>
            </Section>
            {dialog === 'add' && <AddDialog onClose={() => setDialog(undefined)} />}
            {dialog === 'join' && <JoinDialog onClose={() => setDialog(undefined)} />}
          </>
        )
      }}
    </Loaded>
  )
}

function Machine({ row, group }: { row: MachineRow; group: string }) {
  const sessions = useSettings('sessions')
  const chosen = (sessions.book.data.value?.value.sessions as string | undefined) ?? ''
  const notices = useSettings('notices')
  const mutedList = (notices.book.data.value?.value.mutedMachines as string[] | undefined) ?? []
  // The daemon compares the names with no case.
  const others = mutedList.filter((m) => m.toLowerCase() !== row.name.toLowerCase())
  const muted = others.length < mutedList.length
  const mute = notices.book.data.value
    ? () => void notices.set({ mutedMachines: muted ? others : [...others, row.name] })
    : undefined
  return (
    <Line
      title={row.name}
      tags={
        <>
          {row.here && <Tag>this machine</Tag>}
          {row.home && <Tag>HOME</Tag>}
          {(chosen ? chosen === row.name : row.home) && <Tag>SESSIONS</Tag>}
          {muted && <Tag>MUTED</Tag>}
        </>
      }
      sub={
        <span class="f wrap">
          <Status state={row.online ? 'pass' : 'stop'}>{onlineText(row, Date.now())}</Status>
          <span class="n">{row.host}</span>
          {row.version && <span class="n">{row.version}</span>}
        </span>
      }
    >
      {row.slots && (
        <Slots
          used={row.slots.used}
          total={row.slots.total}
          label={`${row.slots.used} of ${row.slots.total} test slots in use`}
        />
      )}
      {session.value?.access === 'full' && (
        <>
          {row.behind && row.online && !row.here && (
            <Button small onClick={() => void update(row)}>
              Update
            </Button>
          )}
          <MachineMenu row={row} group={group} muted={muted} mute={mute} />
        </>
      )}
    </Line>
  )
}

type MenuProps = { row: MachineRow; group: string; muted: boolean; mute: (() => void) | undefined }

function MachineMenu({ row, group, muted, mute }: MenuProps) {
  const home = canHome(session.value)
  const makeHome = async () => {
    const yes = await ask({
      title: `Make ${row.name} the home?`,
      body: `The shared state and the automations move to ${row.name}.`,
      yes: 'Make home',
    })
    if (!yes) return
    const moved = await write(() =>
      send<{ warning?: string }>('POST', '/v1/group/home', { machine: row.name }),
    )
    if (!moved) return
    const note = moved.warning ? { body: moved.warning } : {}
    toast({ title: `Home is now ${row.name}`, state: 'pass', ...note })
  }
  const remove = async () => {
    const yes = await ask({
      title: `Remove ${row.name} from ${group}?`,
      body: `${row.name} gets no more state from the group, and its credential stops.`,
      yes: 'Remove',
      risk: true,
    })
    if (yes) {
      await write(() => send('DELETE', `/v1/group/members/${at(row.name)}`), `${row.name} is removed`)
    }
  }
  const log = { label: 'Read the log', icon: 'note' as const, run: () => navigate('settings/logs') }
  return (
    <Menu
      trigger={<IconButton small icon="more" label={`More for ${row.name}`} />}
      items={[
        { label: 'Update the daemon', icon: 'down', disabled: !row.online, run: () => void update(row) },
        ...(row.here ? [log] : []),
        {
          label: muted ? 'Send notices again' : 'Mute notices',
          icon: 'bell',
          disabled: !mute,
          run: () => mute?.(),
        },
        { label: 'Make home', icon: 'home', disabled: !home || row.home, run: () => void makeHome() },
        'separator',
        {
          label: 'Remove from my machines',
          icon: 'x',
          risk: true,
          disabled: !home || row.here,
          run: () => void remove(),
        },
      ]}
    />
  )
}

export function RunSessionsOn() {
  const group = useGroup()
  const { book, set } = useSettings('sessions')
  return (
    <SettingsBody of={book} page="machines">
      {({ value }) => (
        <div class="fm">
          <SettingRow
            label="Run sessions on"
            help="Work, intake and cleanup use the agent sessions of this machine. Each machine gives its questions."
          >
            {(control) => (
              <Select
                {...control}
                value={(value.sessions as string | undefined) ?? ''}
                options={[
                  { value: '', label: 'The home machine' },
                  ...(group.data.value?.members ?? []).map((m) => ({ value: m.machine, label: m.machine })),
                ]}
                onChange={(e) => void set({ sessions: e.currentTarget.value })}
              />
            )}
          </SettingRow>
        </div>
      )}
    </SettingsBody>
  )
}

// A form of a host and a join code.
function CodeForm({ submit, onSend }: { submit: string; onSend(host: string, code: string): void }) {
  const [host, setHost] = useState('')
  const [code, setCode] = useState('')
  return (
    <form
      class="stack"
      onSubmit={(e) => {
        e.preventDefault()
        onSend(host.trim(), code.trim())
      }}
    >
      <Field label="Machine or address">
        <TextInput required value={host} onInput={(e) => setHost(e.currentTarget.value)} />
      </Field>
      <Field label="Code">
        <TextInput required autocomplete="off" value={code} onInput={(e) => setCode(e.currentTarget.value)} />
      </Field>
      <div class="f end">
        <Button type="submit">{submit}</Button>
      </div>
    </form>
  )
}

function AddDialog({ onClose }: { onClose(): void }) {
  const [invite, setInvite] = useState<GroupInvite>()
  const make = async () => setInvite(await write(() => send<GroupInvite>('POST', '/v1/group/invites', {})))
  const admit = async (host: string, code: string) => {
    const ok = await write(() => post('/v1/group/admit', { host, code }), `${host} joined the group`)
    if (ok !== undefined) onClose()
  }
  return (
    <Dialog title="Add a machine" onClose={onClose}>
      <p class="m">Make a join code, then run the command on the new machine. The code works one time.</p>
      {invite ? (
        <Command text={`oversire join ${invite.via} ${invite.code}`} />
      ) : (
        <Button kind="main" onClick={() => void make()}>
          Make a join code
        </Button>
      )}
      <h3>The new machine shows a code</h3>
      <CodeForm submit="Add" onSend={(host, code) => void admit(host, code)} />
      <div class="f end">
        <Button kind="ghost" onClick={onClose}>
          Close
        </Button>
      </div>
    </Dialog>
  )
}

// For a machine that is alone: it joins the group of a different machine.
function JoinDialog({ onClose }: { onClose(): void }) {
  const peers = useResource(
    'machines:peers',
    (signal) => get<DaemonInfo[]>('/v1/group/peers', { signal }),
    {},
  )
  const [asked, setAsked] = useState<{ host: string; confirm: string }>()
  const [offer, setOffer] = useState<GroupInvite>()
  const request = async (host: string) => {
    const p = await write(() => send<JoinPending>('POST', '/v1/group/ask', { host }))
    if (p) setAsked({ host, confirm: p.confirm })
  }
  const enter = async (host: string, code: string) => {
    const ok = await write(() => post('/v1/group/enter', { host, code }), 'This machine joined the group')
    if (ok !== undefined) onClose()
  }
  const show = async () => setOffer(await write(() => send<GroupInvite>('POST', '/v1/group/offers', {})))
  return (
    <Dialog title="Join a group" onClose={onClose}>
      <p class="m">This machine uses the machines of the group that it joins.</p>
      {asked && (
        <p role="status">
          Request sent to {asked.host}. Approve it there. It must show the code <b>{asked.confirm}</b>.
        </p>
      )}
      <Loaded
        of={peers}
        empty={(list) => (list.length ? undefined : 'No other daemon answers on the tailnet.')}
      >
        {(list) => (
          <Lines label="Found machines">
            {list.map((p) => (
              <Line key={p.machine} title={p.machine} sub={p.version}>
                <Button small onClick={() => void request(p.listen.tailscale || p.machine)}>
                  Ask to join
                </Button>
              </Line>
            ))}
          </Lines>
        )}
      </Loaded>
      <h3>Join with a code</h3>
      <CodeForm submit="Join" onSend={(host, code) => void enter(host, code)} />
      <h3>Or show a code to a member</h3>
      {offer ? (
        <Command text={`oversire group admit ${offer.via} ${offer.code}`} />
      ) : (
        <Button onClick={() => void show()}>Make a code</Button>
      )}
      <div class="f end">
        <Button kind="ghost" onClick={onClose}>
          Close
        </Button>
      </div>
    </Dialog>
  )
}

export function Devices() {
  const group = useGroup()
  const devices = (group.data.value?.devices ?? []).filter((d) => d.kind === 'app' || d.kind === 'cli')
  if (devices.length === 0) return null
  const remove = async (id: string, name: string) => {
    const yes = await ask({
      title: `Remove ${name}?`,
      body: 'Its credential stops. It must pair again to read the daemon.',
      yes: 'Remove',
      risk: true,
    })
    if (yes) await write(() => send('DELETE', `/v1/group/devices/${at(id)}`), `${name} is removed`)
  }
  return (
    <Section title="Apps and command lines" count={devices.length}>
      <Lines label="Apps and command lines">
        {devices.map((d) => (
          <Line
            key={d.deviceId}
            title={d.name}
            tags={<Tag>{d.kind === 'cli' ? 'CLI' : 'APP'}</Tag>}
            sub={`${d.machine} · ${d.lastSeen ? `seen ${ago(d.lastSeen, Date.now())}` : 'never seen'}`}
          >
            <HomeOnly>
              <Button
                small
                kind="risk"
                aria-label={`Remove ${d.name}`}
                onClick={() => void remove(d.deviceId, d.name)}
              >
                Remove
              </Button>
            </HomeOnly>
          </Line>
        ))}
      </Lines>
    </Section>
  )
}

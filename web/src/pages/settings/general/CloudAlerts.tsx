import { useRef, useState } from 'preact/hooks'
import { useResource } from '../../../api/resource'
import { canWrite } from '../../../api/session'
import type { AlertHistoryPage, AlertsState } from '../../../api/wire/alerts'
import { ask } from '../../../ui/ask'
import { Button } from '../../../ui/Button'
import { Dialog } from '../../../ui/Dialog'
import { Field } from '../../../ui/Field'
import { Link } from '../../../ui/Link'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { Select } from '../../../ui/Select'
import { Status, type StatusKind } from '../../../ui/Status'
import { TextInput } from '../../../ui/TextInput'
import { act, readAction, runAction, useAction, write } from '../agents/api'
import { options } from '../agents/model'
import { FormError, Item, List, PickRow, SwitchRow } from '../agents/parts'
import { ChipSet } from './Chipset'
import { alertResult, REQUESTS, requestTitle } from './model'

type Shown = AlertsState & { statusLine: string; error?: string }

const DELAYS = [5, 10, 15, 30, 60].map((n) => ({ value: String(n), label: `${n} min` }))
const ROW_STATES: Record<string, StatusKind> = {
  waiting: 'wait',
  held: 'warn',
  sent: 'pass',
  skipped: 'stop',
}

function AddChannel({ kinds, done, onClose }: AddProps) {
  const form = useRef<HTMLFormElement>(null)
  const [error, setError] = useState<string>()
  const add = async () => {
    const elements = form.current?.elements
    const value = (name: string) => elements?.namedItem(name) as HTMLInputElement
    // The webhook URL is a secret: its field is empty before the call.
    const url = value('url').value
    value('url').value = ''
    const failed = await write('Channel added', () =>
      runAction('alerts.channelAdd', { kind: value('kind').value, name: value('name').value.trim(), url }),
    )
    await done()
    if (failed) setError(failed)
    else onClose()
  }
  const open = kinds.filter((k) => k.available)
  return (
    <Dialog title="Add a channel" onClose={onClose} width={440}>
      <form
        ref={form}
        class="secret"
        onSubmit={(e) => {
          e.preventDefault()
          void add()
        }}
      >
        <Field label="Kind">
          <Select
            name="kind"
            value={open[0]?.kind ?? ''}
            options={open.map((k) => ({ value: k.kind, label: k.title }))}
          />
        </Field>
        <Field label="Name">
          <TextInput name="name" required />
        </Field>
        <Field label="Webhook URL" hint={open[0]?.help ?? 'The cloud keeps it sealed.'}>
          <TextInput name="url" type="password" autocomplete="off" required />
        </Field>
        <FormError text={error} />
        <div class="f end">
          <Button kind="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" kind="main" disabled={!canWrite.value}>
            Add
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

type AddProps = { kinds: Shown['kinds']; done(): Promise<unknown>; onClose(): void }

function Recent({ channels }: { channels: Record<string, string> }) {
  const history = useResource(
    'action:alerts.history',
    (signal) => readAction<AlertHistoryPage>('alerts.history', { days: 7 }, signal),
    { store: true },
  )
  return (
    <Section title="Recent alerts">
      <Loaded of={history} empty={(d) => (d.rows.length ? undefined : 'No alert in the last 7 days.')}>
        {(d) => (
          <ul class="rows" aria-label="Recent alerts">
            {d.rows.slice(0, 50).map((r) => (
              <li key={`${r.wait}:${r.startedAt}`} class="row tall gen-alert">
                <div class="two">
                  <b>{requestTitle(r)}</b>
                  <div class="s m">
                    {[r.project ?? r.repo, r.machine, new Date(r.startedAt).toLocaleString()]
                      .filter(Boolean)
                      .join(' · ')}
                  </div>
                </div>
                <Status state={r.reason === 'failed' ? 'fail' : (ROW_STATES[r.state] ?? 'idle')}>
                  {alertResult(r, Date.now(), channels)}
                </Status>
              </li>
            ))}
          </ul>
        )}
      </Loaded>
      <p class="s m">A wait that ends before the delay sends nothing. This list keeps 7 days.</p>
    </Section>
  )
}

export function CloudAlerts() {
  const alerts = useAction<Shown>('alerts.show')
  const [adding, setAdding] = useState(false)
  const off = !canWrite.value
  const set = (patch: object) => void act('', () => runAction('alerts.set', patch), alerts)
  const data = alerts.data.value

  // A machine with no cloud gives no state: the text of the daemon tells why.
  if (!data && alerts.error.value) {
    return (
      <Section title="Cloud alerts">
        <p class="m">{alerts.error.value.message}</p>
        <p>
          <Link class="lk" to="settings/vendors">
            Set up the cloud
          </Link>
        </p>
      </Section>
    )
  }

  const remove = async (id: string, name: string) => {
    const yes = await ask({
      title: `Remove ${name}?`,
      body: 'The cloud deletes the webhook URL of this channel.',
      yes: 'Remove',
      risk: true,
    })
    if (yes) await act('', () => runAction('alerts.channelRemove', { id }), alerts)
  }

  return (
    <Loaded of={alerts}>
      {(a) =>
        a.access === 'plan' ? (
          <Section title="Cloud alerts">
            <p class="m">Cloud alerts are in the paid plans.</p>
          </Section>
        ) : (
          <>
            <Section title="Cloud alerts">
              <FormError text={a.error} />
              <div class="fm">
                <SwitchRow
                  label="Send cloud alerts"
                  help={a.statusLine}
                  checked={a.settings.enabled}
                  onChange={(enabled) => set({ enabled })}
                />
                <PickRow
                  label="Alert after"
                  help="The cloud first checks that the request still waits and that the session is open."
                  value={String(a.settings.delayMin)}
                  options={options(DELAYS, String(a.settings.delayMin))}
                  onPick={(v) => set({ delayMin: Number(v) })}
                />
                <SwitchRow
                  label="Put the request text in the alert"
                  help="Off: the channel gets the project, the machine and the kind of request. The text stays on your machines."
                  checked={a.settings.includeText}
                  onChange={(includeText) => set({ includeText })}
                />
              </div>
              <ChipSet
                label="Alert for"
                keys={REQUESTS}
                on={(key) => a.settings.requests.includes(key as never)}
                save={(key, on) =>
                  set({
                    requests: REQUESTS.map((r) => r.value).filter((r) =>
                      r === key ? on : a.settings.requests.includes(r),
                    ),
                  })
                }
              />
            </Section>
            <Section
              title="Channels"
              end={
                <Button small disabled={off} onClick={() => setAdding(true)}>
                  Add a channel
                </Button>
              }
            >
              {a.channels.length ? (
                <List label="Channels">
                  {a.channels.map((c) => (
                    <Item
                      key={c.id}
                      title={
                        <>
                          <b>{c.name}</b>
                          <span class="s m">{c.kind}</span>
                          {c.state === 'paused' && (
                            <Status state="warn">
                              Paused{c.pausedStatus ? `: it answered ${c.pausedStatus}` : ''}
                            </Status>
                          )}
                        </>
                      }
                      sub={[
                        c.target,
                        c.lastSentAt ? `last sent ${new Date(c.lastSentAt).toLocaleString()}` : '',
                      ]
                        .filter(Boolean)
                        .join(' · ')}
                    >
                      <Button
                        small
                        disabled={off}
                        aria-label={`Send a test to ${c.name}`}
                        onClick={() =>
                          void act('Sent a test', () => runAction('alerts.channelTest', { id: c.id }), alerts)
                        }
                      >
                        Send a test
                      </Button>
                      <Button
                        small
                        kind="risk"
                        disabled={off}
                        aria-label={`Remove ${c.name}`}
                        onClick={() => void remove(c.id, c.name)}
                      >
                        Remove
                      </Button>
                    </Item>
                  ))}
                </List>
              ) : (
                <p class="s m">No channel. Each alert goes to all channels.</p>
              )}
            </Section>
            <Recent channels={Object.fromEntries(a.channels.map((c) => [c.id, c.kind]))} />
            {adding && (
              <AddChannel kinds={a.kinds} done={() => alerts.reload()} onClose={() => setAdding(false)} />
            )}
          </>
        )
      }
    </Loaded>
  )
}

import { useRef, useState } from 'preact/hooks'
import { canWrite } from '../../../api/session'
import { ask } from '../../../ui/ask'
import { Button } from '../../../ui/Button'
import { Facts } from '../../../ui/Facts'
import { Field } from '../../../ui/Field'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { Status, type StatusKind } from '../../../ui/Status'
import { TextInput } from '../../../ui/TextInput'
import { act, runAction, useAction, write } from '../agents/api'
import { FormError, SwitchRow, TextRow } from '../agents/parts'
import { HomeOnly } from '../frame/HomeOnly'
import { fixable, HOOK_WORDS, type Hook, isLive } from './model'

type CloudStatus = {
  enabled: boolean
  signedIn: boolean
  state: 'off' | 'live' | 'connecting' | 'error'
  error?: string
  url?: string
  missingText?: string
  hub?: {
    retentionHours: number
    rowsWrittenToday: number
    lastWebhookAt?: string | null
    devices: { name: string; connected: boolean }[]
  }
}

const STATES: Record<CloudStatus['state'], { state: StatusKind; word: string }> = {
  off: { state: 'idle', word: 'Off, the home machine polls' },
  live: { state: 'pass', word: 'Live' },
  connecting: { state: 'wait', word: 'Connects, polls meanwhile' },
  error: { state: 'fail', word: 'Error, polls meanwhile' },
}

function SignIn({ url, done }: { url: string; done(): Promise<unknown> }) {
  const form = useRef<HTMLFormElement>(null)
  const [error, setError] = useState<string>()
  const connect = async () => {
    const elements = form.current?.elements
    const address = elements?.namedItem('url') as HTMLInputElement
    const code = elements?.namedItem('credential') as HTMLInputElement
    const credential = code.value
    code.value = ''
    setError(
      await write('Connected', () =>
        runAction('cloud.login', { ...(address.value && { url: address.value }), credential }),
      ),
    )
    await done()
  }
  return (
    <form
      ref={form}
      class="secret"
      onSubmit={(e) => {
        e.preventDefault()
        void connect()
      }}
    >
      <p class="m">Connect the home machine to get webhooks in place of polls.</p>
      <Field label="Cloud URL" hint="The OverSire Cloud console shows it.">
        <TextInput name="url" type="url" defaultValue={url} />
      </Field>
      <Field label="Pairing code" hint="Get one in the console. A device token works too.">
        <TextInput name="credential" type="password" autocomplete="off" required />
      </Field>
      <FormError text={error} />
      <div class="f">
        <Button type="submit" kind="main" disabled={!canWrite.value}>
          Connect
        </Button>
      </div>
    </form>
  )
}

function Webhooks() {
  const hooks = useAction<{ hooks: Hook[] }>('cloud.hooks')
  const repair = () => void act('', () => runAction('cloud.repairHooks'), hooks)
  return (
    <Section
      title="Webhooks"
      end={
        hooks.data.value?.hooks.some(fixable) && (
          <HomeOnly>
            <Button small disabled={!canWrite.value} onClick={repair}>
              Repair all
            </Button>
          </HomeOnly>
        )
      }
    >
      <Loaded
        of={hooks}
        empty={(d) => (d.hooks.length ? undefined : 'Track a repository or a project to add a webhook.')}
      >
        {(d) => (
          <ul class="rows" aria-label="Webhooks">
            {d.hooks.map((h) => (
              <li key={`${h.vendor}:${h.target}`} class="row tall">
                <div class="two">
                  <b>{h.target}</b>
                  <div class="s m">{[h.vendor, h.detail, h.hint].filter(Boolean).join(' · ')}</div>
                </div>
                <Status state={isLive(h) ? 'pass' : h.state === 'error' ? 'fail' : 'warn'}>
                  {HOOK_WORDS[h.state] ?? h.state}
                </Status>
              </li>
            ))}
          </ul>
        )}
      </Loaded>
    </Section>
  )
}

export function Cloud() {
  const status = useAction<CloudStatus>('cloud.status')
  const off = !canWrite.value
  const disconnect = async () => {
    const yes = await ask({
      title: 'Disconnect from the cloud?',
      body: 'The home machine deletes its device token and polls. The webhooks and the other machines stay.',
      yes: 'Disconnect',
      risk: true,
    })
    if (yes) await act('', () => runAction('cloud.logout'), status)
  }
  return (
    <>
      <Section title="Cloud">
        <Loaded of={status}>
          {(s) =>
            !s.signedIn ? (
              <HomeOnly>
                <SignIn url={s.url ?? ''} done={() => status.reload()} />
              </HomeOnly>
            ) : (
              <>
                <p role="status">
                  <Status state={STATES[s.state].state}>{STATES[s.state].word}</Status>
                </p>
                <FormError text={s.error} />
                {s.missingText && <p class="note">{s.missingText}</p>}
                <Facts
                  items={[
                    { term: 'Address', value: s.url ?? '' },
                    ...(s.hub
                      ? [
                          { term: 'Devices', value: s.hub.devices.map((d) => d.name).join(', ') },
                          {
                            term: 'Last webhook',
                            value: s.hub.lastWebhookAt
                              ? new Date(s.hub.lastWebhookAt).toLocaleString()
                              : 'None yet',
                          },
                          { term: 'Writes today', value: s.hub.rowsWrittenToday.toLocaleString() },
                        ]
                      : []),
                  ]}
                />
                <div class="fm">
                  <HomeOnly>
                    <SwitchRow
                      label="Live updates"
                      help="Off: the home machine polls, and the cloud keeps the webhooks."
                      checked={s.enabled}
                      onChange={(on) => void act('', () => runAction('cloud.setEnabled', { on }), status)}
                    />
                  </HomeOnly>
                  {s.hub && (
                    <TextRow
                      label="Keep events for"
                      help="In hours, from 1 to 720."
                      type="number"
                      value={String(s.hub.retentionHours)}
                      onSave={(v) =>
                        void act('', () => runAction('cloud.setRetention', { hours: Number(v) }), status)
                      }
                    />
                  )}
                </div>
                <div class="f gen-acts">
                  <HomeOnly>
                    <Button small kind="risk" disabled={off} onClick={() => void disconnect()}>
                      Disconnect
                    </Button>
                  </HomeOnly>
                </div>
              </>
            )
          }
        </Loaded>
      </Section>
      {status.data.value?.signedIn && <Webhooks />}
    </>
  )
}

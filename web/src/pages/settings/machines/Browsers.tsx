// The paired browsers of the group, the pairing code, the HTTPS address and the sign out.
import { useState } from 'preact/hooks'
import { get, send } from '../../../api/client'
import { useResource } from '../../../api/resource'
import { canWrite, session } from '../../../api/session'
import type { WebCode, WebDevice, WebDevicesPage, WebHttps } from '../../../api/wire/web'
import { navigate } from '../../../shell/router'
import { ask } from '../../../ui/ask'
import { Button } from '../../../ui/Button'
import { Dialog } from '../../../ui/Dialog'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { Select } from '../../../ui/Select'
import { Switch } from '../../../ui/Switch'
import { Tag } from '../../../ui/Tag'
import { HomeOnly } from '../frame/HomeOnly'
import { write } from './api'
import { Command, Line, Lines } from './Line'
import { accessWord, ago, canHome } from './model'

export function Browsers() {
  const devices = useResource(
    'machines:browsers',
    (signal) => get<WebDevicesPage>('/v1/web/devices', { signal }),
    ['state/group'],
  )
  const https = useResource('machines:https', (signal) => get<WebHttps>('/v1/web/https', { signal }), [
    'state/group',
  ])
  const [code, setCode] = useState<WebCode>()
  const s = session.value
  const pair = async () => setCode(await write(() => send<WebCode>('POST', '/v1/web/codes', {})))
  const change = async (d: WebDevice, access: string) => {
    const own = d.deviceId === s?.deviceId && access !== 'full'
    const yes =
      !own ||
      (await ask({
        title: 'Change the access of this browser?',
        body: 'This browser can then only read and answer. A different browser must give full access again.',
        yes: 'Change',
      }))
    if (yes) {
      await write(
        () => send('PUT', `/v1/web/devices/${encodeURIComponent(d.deviceId)}`, { access }),
        `${d.name}: ${accessWord(access)}`,
      )
    }
    await devices.reload()
  }
  const remove = async (d: WebDevice) => {
    const yes = await ask({
      title: `Remove ${d.name}?`,
      body: 'The browser loses its access. It must pair again.',
      yes: 'Remove',
      risk: true,
    })
    if (!yes) return
    await write(
      () => send('DELETE', `/v1/group/devices/${encodeURIComponent(d.deviceId)}`),
      `${d.name} is removed`,
    )
    await devices.reload()
  }
  const signOut = async () => {
    const yes = await ask({ title: 'Sign out this browser?', body: 'It must pair again.', yes: 'Sign out' })
    if (!yes) return
    if ((await write(() => send<unknown>('DELETE', '/v1/web/session'))) !== undefined) {
      navigate('pair', { replace: true })
    }
  }
  const setHttps = async (on: boolean) => {
    await write(() => send('PUT', '/v1/web/https', { on }))
    await https.reload()
  }
  return (
    <Section
      title="Browsers"
      end={
        <HomeOnly>
          <Button small icon="plus" onClick={() => void pair()}>
            Pair a browser
          </Button>
        </HomeOnly>
      }
    >
      <Loaded of={devices} empty={(page) => (page.devices.length ? undefined : 'No browser is paired.')}>
        {(page) => (
          <Lines label="Browsers" cols="dev">
            {page.devices.map((d) => (
              <Line
                key={d.deviceId}
                title={d.name}
                tags={d.deviceId === s?.deviceId && <Tag>this browser</Tag>}
                sub={`Paired ${new Date(d.pairedAt).toLocaleDateString()}`}
                cells={[
                  '',
                  '',
                  <span class="fact">
                    {d.active
                      ? 'Open now'
                      : d.lastSeen
                        ? `seen ${ago(d.lastSeen, Date.now())}`
                        : 'never seen'}
                  </span>,
                ]}
              >
                <Select
                  aria-label={`Access of ${d.name}`}
                  disabled={!canWrite.value}
                  value={d.access ?? 'answer'}
                  options={['full', 'answer'].map((value) => ({ value, label: accessWord(value) }))}
                  onChange={(e) => void change(d, e.currentTarget.value)}
                />
                {canWrite.value && d.deviceId !== s?.deviceId && (
                  <Button small kind="risk" aria-label={`Remove ${d.name}`} onClick={() => void remove(d)}>
                    Remove
                  </Button>
                )}
              </Line>
            ))}
          </Lines>
        )}
      </Loaded>
      <Loaded of={https}>
        {(h) => (
          <div class="fm">
            <div>
              <Switch
                label="HTTPS address"
                checked={h.on}
                disabled={!canWrite.value || !canHome(s)}
                onChange={(on) => void setHttps(on)}
              />
              <p class="s m">
                {h.error ??
                  (h.url
                    ? `The web app is also at ${h.url}`
                    : 'A browser on another device needs it for notices and screen capture.')}
                {!canHome(s) && ' Do this on the home machine.'}
              </p>
            </div>
          </div>
        )}
      </Loaded>
      {s && !s.local && (
        <Button small onClick={() => void signOut()}>
          Sign out this browser
        </Button>
      )}
      {code && (
        <Dialog title="Pair a browser" onClose={() => setCode(undefined)}>
          <p class="m">
            Open this address in the new browser, then type the code. It works one time, until{' '}
            {new Date(code.expiresAt).toLocaleTimeString()}.
          </p>
          <Command text={code.url} />
          <p class="paircode">{code.code}</p>
          <div class="f end">
            <Button kind="ghost" onClick={() => setCode(undefined)}>
              Close
            </Button>
          </div>
        </Dialog>
      )}
    </Section>
  )
}

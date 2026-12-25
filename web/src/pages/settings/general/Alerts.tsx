import { useState } from 'preact/hooks'
import { send } from '../../../api/client'
import { canWrite } from '../../../api/session'
import { notices as pageNotices } from '../../../shell/notices'
import { Button } from '../../../ui/Button'
import { Link } from '../../../ui/Link'
import { Section } from '../../../ui/Section'
import { StatusGlyph } from '../../../ui/StatusGlyph'
import { Tag } from '../../../ui/Tag'
import { act, runAction } from '../agents/api'
import { Item, List, PickRow, SwitchRow } from '../agents/parts'
import { SettingRow } from '../frame/SettingRow'
import { SettingsBody, type Section as SettingsSection, useSettings } from '../frame/useSettings'
import { ChipSet } from './Chipset'
import { CloudAlerts } from './CloudAlerts'
import { type Pick, pickOf, pickValues, read, type Top } from './model'

const PICKS: { value: Pick; label: string }[] = [
  { value: 'sound', label: 'Notice and sound' },
  { value: 'notice', label: 'Notice' },
  { value: 'off', label: 'Off' },
]
const TOPS: [Top, string][] = [
  ['asks', 'An agent asks'],
  ['fails', 'A run fails'],
  ['ready', 'Work is ready to review'],
]
const CI = [
  { value: 'started', label: 'Started' },
  { value: 'succeeded', label: 'Passed' },
  { value: 'failed', label: 'Failed' },
  { value: 'cancelled', label: 'Cancelled' },
  { value: 'other', label: 'Other endings' },
]
const ITEMS = [
  ['comment', 'New comment'],
  ['status', 'Status changes'],
  ['added', 'Item is added'],
  ['closed', 'Item is closed or done'],
  ['otherFields', 'Other fields change'],
] as const
const WHOSE = [
  ['any', 'Any item'],
  ['mine', 'My items'],
] as const

// A browser gives notices only on a secure address.
function Allow() {
  const can = isSecureContext && 'Notification' in globalThis
  const [state, setState] = useState(can ? Notification.permission : undefined)
  if (!state) return null
  return (
    <div class="fr">
      <div class="grow">
        <b class="gen-label">Notices in this browser</b>
        {state === 'denied' && <p class="s m">The browser blocks them. Change it in the browser settings.</p>}
      </div>
      <span role="status">
        {state === 'granted' && (
          <span class="f">
            <StatusGlyph state="pass" />
            Allowed
          </span>
        )}
      </span>
      {state === 'default' && (
        <Button onClick={() => void pageNotices.allow().then(() => setState(Notification.permission))}>
          Allow notices in this browser
        </Button>
      )}
    </div>
  )
}

function Notices() {
  const book = useSettings('notices' as SettingsSection)
  const test = () => void act('Sent a test notice', () => send('POST', '/v1/notices/test', {}))
  return (
    <SettingsBody of={book.book} page="alerts">
      {({ value }) => {
        const flag = (path: string) => ({
          checked: !!read(value, path),
          onChange: (on: boolean) => void book.set({ [path]: on }),
        })
        const quiet = (end: 'from' | 'to') => (
          <input
            type="time"
            class="inp"
            aria-label={`Quiet hours ${end}`}
            disabled={!canWrite.value}
            value={String(read(value, `quiet.${end}`) ?? '')}
            onChange={(e) => void book.set({ [`quiet.${end}`]: e.currentTarget.value })}
          />
        )
        return (
          <>
            <div class="fm">
              {TOPS.map(([which, label]) => (
                <PickRow
                  key={which}
                  label={label}
                  value={pickOf(value, which)}
                  options={PICKS}
                  onPick={(v) => void book.set(pickValues(which, v as Pick))}
                />
              ))}
              <SettingRow label="Quiet hours" help="No notice in this time. Empty: no quiet hours.">
                {() => (
                  <span class="f gen-quiet">
                    {quiet('from')}
                    <span class="s m">to</span>
                    {quiet('to')}
                  </span>
                )}
              </SettingRow>
              <SettingRow label="Test">
                {(c) => (
                  <Button {...c} onClick={test}>
                    Show a notice
                  </Button>
                )}
              </SettingRow>
              <Allow />
              <SwitchRow label="Blue dot on the menu bar icon" {...flag('unreadDot')} />
            </div>
            <Section title="CI runs">
              <ChipSet
                label="CI runs"
                keys={CI}
                on={(key) => !!read(value, `ci.${key}`)}
                save={(key, on) => void book.set({ [`ci.${key}`]: on })}
              />
              <p class="s m">A flaky workflow runs again one time first.</p>
            </Section>
            <Section title="Tracker items">
              <table class="gen-grid">
                <thead>
                  <tr>
                    <th scope="col">Event</th>
                    {WHOSE.map(([, label]) => (
                      <th key={label} scope="col">
                        {label}
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody>
                  {ITEMS.map(([event, label]) => (
                    <tr key={event}>
                      <th scope="row">{label}</th>
                      {WHOSE.map(([whose, group]) => (
                        <td key={whose}>
                          <input
                            type="checkbox"
                            class="ck"
                            aria-label={`${label}: ${group}`}
                            disabled={!canWrite.value}
                            checked={!!read(value, `items.${event}.${whose}`)}
                            onChange={(e) =>
                              void book.set({ [`items.${event}.${whose}`]: e.currentTarget.checked })
                            }
                          />
                        </td>
                      ))}
                    </tr>
                  ))}
                </tbody>
              </table>
            </Section>
            <Section title="Agents and mentions">
              <div class="fm">
                <SwitchRow label="Someone mentions me" {...flag('items.mention')} />
                <SwitchRow label="Assigned to me" {...flag('items.assigned')} />
                <SwitchRow label="New intake item" {...flag('items.intake')} />
                <SwitchRow
                  label="OverSire problems"
                  help="A background job of OverSire fails, for example an AI job or a poll. Logs shows the details."
                  {...flag('ci.problems')}
                />
              </div>
            </Section>
          </>
        )
      }}
    </SettingsBody>
  )
}

type Entry = { muted?: boolean; notifications?: unknown }

function Overrides() {
  const projects = useSettings('projects')
  return (
    <Section title="Project overrides">
      <SettingsBody of={projects.book} page="alerts">
        {({ value }) => {
          const entries = Object.entries((read(value, 'settings') ?? {}) as Record<string, Entry>).filter(
            ([, e]) => e.muted || e.notifications,
          )
          if (!entries.length) return <p class="s m">Each project uses these defaults.</p>
          return (
            <List label="Project overrides">
              {entries.map(([key, e]) => (
                <Item
                  key={key}
                  title={
                    <>
                      <b>{key}</b>
                      <Tag>{e.muted ? 'Muted' : 'Own notifications'}</Tag>
                    </>
                  }
                >
                  <Link
                    class="btn sm"
                    to={`project/${key}/settings/notifications`}
                    aria-label={`Notifications of ${key}`}
                  >
                    Open
                  </Link>
                  {e.muted && (
                    <Button
                      small
                      disabled={!canWrite.value}
                      aria-label={`Unmute ${key}`}
                      onClick={() =>
                        void act(
                          '',
                          () => runAction('project.setLook', { project: key, muted: false }),
                          projects.book,
                        )
                      }
                    >
                      Unmute
                    </Button>
                  )}
                </Item>
              ))}
            </List>
          )
        }}
      </SettingsBody>
    </Section>
  )
}

export function Alerts() {
  return (
    <>
      <Notices />
      <Overrides />
      <CloudAlerts />
    </>
  )
}

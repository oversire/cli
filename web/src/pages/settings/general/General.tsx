import { useState } from 'preact/hooks'
import { send } from '../../../api/client'
import { canWrite } from '../../../api/session'
import type { ArborState } from '../../../api/wire/arbor'
import type { ArtifactSettings, ArtifactsPage } from '../../../api/wire/artifact'
import type { DaemonInfo, UpdateStatus } from '../../../api/wire/daemon'
import { firstPage, type Theme, theme } from '../../../shell/prefs'
import { Button } from '../../../ui/Button'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { Segmented } from '../../../ui/Segmented'
import { Status } from '../../../ui/Status'
import { toast } from '../../../ui/toast'
import { act, runAction, useAction, useGet, write } from '../agents/api'
import { options } from '../agents/model'
import { PickRow, PromptRow, SwitchRow, TextRow } from '../agents/parts'
import { SettingRow } from '../frame/SettingRow'
import { SettingsBody, useSettings } from '../frame/useSettings'
import { type BackupStatus, backupFault, backupWhen, lastCopy, read } from './model'

const FIRST_PAGES = [
  { value: '', label: 'Home' },
  { value: 'work', label: 'Work' },
  { value: 'intake', label: 'Intake' },
  { value: 'runs', label: 'Runs' },
  { value: 'sessions', label: 'Sessions' },
  { value: 'prs', label: 'Pull requests' },
  { value: 'artifacts', label: 'Artifacts' },
  { value: 'insights', label: 'Insights' },
]

const count = (n: number) => ({ value: String(n), label: n ? String(n) : 'All' })
const minutes = (n: number) => ({ value: String(n), label: `${n} min` })
const megabytes = (n: number) => ({ value: String(n * 1024 * 1024), label: `${n} MB` })

function Browser() {
  return (
    <Section title="This browser">
      <div class="fm">
        <SettingRow label="Theme">
          {() => (
            <Segmented
              label="Theme"
              value={theme.value || 'system'}
              options={[
                { value: 'system', label: 'System' },
                { value: 'light', label: 'Light' },
                { value: 'dark', label: 'Dark' },
              ]}
              onChange={(v) => {
                theme.value = v as Theme
              }}
            />
          )}
        </SettingRow>
        <PickRow
          label="First page"
          help="The page that a new tab opens."
          value={firstPage.value}
          options={FIRST_PAGES}
          onPick={(v) => {
            firstPage.value = v
          }}
        />
      </div>
    </Section>
  )
}

function Items() {
  const projects = useSettings('projects')
  return (
    <Section title="Items">
      <SettingsBody of={projects.book} page="general">
        {({ value }) => {
          const n = (path: string) => String(read(value, path) ?? 0)
          const pick = (path: string) => (v: string) => void projects.set({ [path]: Number(v) })
          const flag = (path: string) => (on: boolean) => void projects.set({ [path]: on })
          return (
            <div class="fm">
              <PickRow
                label="Items per project"
                value={n('itemsPerProject')}
                options={options([count(10), count(25), count(0)], n('itemsPerProject'))}
                onPick={pick('itemsPerProject')}
              />
              <SwitchRow
                label="Reopen a done parent with open sub-items"
                help="It goes back to its last open state, with a comment. One time for each close."
                checked={!!read(value, 'reopenOpenParents')}
                onChange={flag('reopenOpenParents')}
              />
              <PickRow
                label="Check trackers every"
                help="For workspaces without a webhook or a live stream, and when the cloud is off."
                value={n('pollMinutes')}
                options={options([2, 5, 10, 15, 30].map(minutes), n('pollMinutes'))}
                onPick={pick('pollMinutes')}
              />
            </div>
          )
        }}
      </SettingsBody>
    </Section>
  )
}

function Backup() {
  const book = useSettings('backup')
  const status = useAction<BackupStatus>('backup.status')
  const [busy, setBusy] = useState(false)
  const run = async () => {
    if (busy) return
    setBusy(true)
    let done = ''
    const failed = await write(
      '',
      async () => {
        done = await runAction('backup.now')
      },
      status,
    )
    toast(failed ? { title: failed, state: 'fail' } : { title: done, state: 'pass' })
    setBusy(false)
  }
  return (
    <Section title="Backup">
      <SettingsBody of={book.book} page="general">
        {({ value }) => (
          <Loaded of={status}>
            {(s) => (
              <>
                {s.fault && (
                  <div class="note" role="alert">
                    <Status state="fail">
                      The last backup failed{s.faultAt ? ` ${backupWhen(s.faultAt, new Date())}` : ''}
                    </Status>
                    <span class="s m">{backupFault(s)}</span>
                  </div>
                )}
                <div class="fm">
                  <TextRow
                    label="Folder"
                    help="Use a disk that is not the disk of the home machine. OverSire makes a copy each day."
                    value={String(read(value, 'folder') ?? '')}
                    onSave={(folder) => void book.set({ folder }).then(() => status.reload())}
                  />
                  <div class="fr">
                    <div class="grow">
                      <span class="gen-label">Last good copy</span>
                      <p class="s m">{lastCopy(s, new Date())}</p>
                    </div>
                    {s.lastGood && !s.fault && <Status state="pass">Checked</Status>}
                    <Button
                      small
                      disabled={!canWrite.value || !s.folder}
                      aria-disabled={busy}
                      onClick={() => void run()}
                    >
                      {busy ? 'Backs up' : 'Back up now'}
                    </Button>
                  </div>
                </div>
              </>
            )}
          </Loaded>
        )}
      </SettingsBody>
    </Section>
  )
}

// Quick capture and new sessions are in the section "projects" of the book.
function Capture() {
  const projects = useSettings('projects')
  return (
    <SettingsBody of={projects.book} page="general">
      {({ value }) => {
        const flag = (path: string) => ({
          checked: !!read(value, path),
          onChange: (on: boolean) => void projects.set({ [path]: on }),
        })
        const prompt = (path: string) => ({
          value: String(read(value, path) ?? ''),
          onSave: (v: string) => void projects.set({ [path]: v }),
          onReset: () => void projects.set({ [path]: null }),
        })
        const limit = String(read(value, 'capture.session.maxBytes') ?? 0)
        return (
          <>
            <Section title="Quick capture">
              <div class="fm">
                <SwitchRow label="New item from any app" {...flag('capture.enabled')} />
                <SwitchRow
                  label="Put the clipboard text in the description"
                  help="Only when the clipboard has text."
                  {...flag('capture.pasteClipboard')}
                />
                <SwitchRow
                  label="Write the title with AI at once"
                  help="It needs AI for short jobs. AI also picks the project."
                  {...flag('capture.aiTitle')}
                />
              </div>
            </Section>
            <Section title="New session">
              <div class="fm">
                <SwitchRow
                  label="Create an intake item by default"
                  help="The capture panel keeps the last choice."
                  {...flag('capture.session.intake')}
                />
                <PickRow
                  label="File limit without intake"
                  help="The total size that goes to the sessions machine."
                  value={limit}
                  options={options([megabytes(5), megabytes(10), megabytes(25)], limit)}
                  onPick={(v) => void projects.set({ 'capture.session.maxBytes': Number(v) })}
                />
              </div>
              <PromptRow label="Prompt with an intake item" {...prompt('runtime.sessionIntakePrompt')} />
              <PromptRow label="Prompt with files only" {...prompt('runtime.sessionFilesPrompt')} />
            </Section>
          </>
        )
      }}
    </SettingsBody>
  )
}

function Snap() {
  const snap = useSettings('snap')
  return (
    <Section title="Snap basket">
      <SettingsBody of={snap.book} page="general">
        {({ value }) => {
          const days = String(read(value, 'keepDays') ?? 30)
          return (
            <div class="fm">
              <PickRow
                label="Send the basket with"
                value={String(read(value, 'sendMode') ?? 'agent')}
                options={[
                  { value: 'agent', label: 'An agent' },
                  { value: 'intake', label: 'An intake item' },
                ]}
                onPick={(v) => void snap.set({ sendMode: v })}
              />
              <PickRow
                label="Keep sent baskets"
                value={days}
                options={options(
                  [7, 30, 90].map((n) => ({ value: String(n), label: `${n} days` })),
                  days,
                )}
                onPick={(v) => void snap.set({ keepDays: Number(v) })}
              />
            </div>
          )
        }}
      </SettingsBody>
    </Section>
  )
}

const ARBOR_WORDS: Record<ArborState['state'], string> = {
  off: 'Off',
  starting: 'Starts',
  running: 'Runs',
  old: 'Old version',
  failed: 'Failed',
  unsupported: 'Not on this system',
}

function updateText(u: UpdateStatus): string {
  if (u.error) return u.fix ? `${u.error} ${u.fix}` : u.error
  if (u.installed) return `Installed ${u.installed}. The daemon starts again.`
  return u.latest ? `The newest release is ${u.latest}.` : 'No check yet.'
}

function ThisMachine() {
  const arbor = useGet<ArborState>('/v1/arbor')
  const art = useGet<ArtifactSettings>('/v1/artifact-settings')
  const all = useGet<ArtifactsPage>('/v1/artifacts?all=1')
  const info = useGet<DaemonInfo>('/v1/whoami')
  const [checking, setChecking] = useState(false)
  const systems = (all.data.value?.artifacts ?? []).filter((a) => a.kind === 'design-system')
  const check = async () => {
    setChecking(true)
    await act('Checked for a new version', () => send<UpdateStatus>('POST', '/v1/update'), info)
    setChecking(false)
  }
  return (
    <Section title={`This machine${info.data.value ? `: ${info.data.value.machine}` : ''}`}>
      <Loaded of={arbor}>
        {(a) => (
          <div class="fm">
            <SwitchRow
              label="Code viewer (Arbor)"
              help={`${ARBOR_WORDS[a.state]}${a.version ? ` · ${a.version}` : ''}${a.error ? ` · ${a.error}` : ''}`}
              checked={a.enabled}
              onChange={(on) =>
                void act('Saved', () => send('PUT', '/v1/arbor/settings', { enabled: on }), arbor)
              }
            />
          </div>
        )}
      </Loaded>
      <Loaded of={art}>
        {(s) => (
          <div class="fm">
            <PickRow
              label="Default design system"
              help="New artifacts use it."
              value={s.designSystem ?? ''}
              options={options(
                [
                  { value: '', label: 'None' },
                  ...systems.map((a) => ({ value: a.id, label: a.title ?? a.name })),
                ],
                s.designSystem ?? '',
              )}
              onPick={(v) =>
                void act(
                  'Saved',
                  () => send('PUT', '/v1/artifact-settings', v ? { designSystem: v } : {}),
                  art,
                )
              }
            />
          </div>
        )}
      </Loaded>
      <Loaded of={info}>
        {(d) => (
          <div class="fm">
            <SettingRow
              label={`Daemon version ${d.version}`}
              help={`${d.update ? updateText(d.update) : 'No check yet.'} A new release installs at once.`}
            >
              {(c) => (
                <Button {...c} disabled={c.disabled || checking || !canWrite.value} onClick={check}>
                  {checking ? 'Checks' : 'Check now'}
                </Button>
              )}
            </SettingRow>
          </div>
        )}
      </Loaded>
    </Section>
  )
}

export function General() {
  return (
    <>
      <Browser />
      <Items />
      <Backup />
      <Capture />
      <Snap />
      <ThisMachine />
    </>
  )
}

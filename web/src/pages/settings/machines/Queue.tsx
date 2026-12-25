// The queue of each project with its autopilot, the queue rules, the clean up of worktrees and the areas.
import { useState } from 'preact/hooks'
import { useResource } from '../../../api/resource'
import { canWrite } from '../../../api/session'
import type { AutopilotPreview, AutopilotStatus } from '../../../api/wire/app-call'
import type { ProjectList } from '../../../api/wire/work'
import { ask } from '../../../ui/ask'
import { Button } from '../../../ui/Button'
import { Dialog } from '../../../ui/Dialog'
import { Loaded } from '../../../ui/Loaded'
import { Menu } from '../../../ui/Menu'
import { Section } from '../../../ui/Section'
import { Select } from '../../../ui/Select'
import { Status, type StatusKind } from '../../../ui/Status'
import { Switch } from '../../../ui/Switch'
import { TextInput } from '../../../ui/TextInput'
import { SettingRow, useDraft } from '../frame/SettingRow'
import { SettingsBody, useSettings } from '../frame/useSettings'
import { act, read } from './api'
import { Line, Lines } from './Line'

// Each tracked project with its autopilot. autopilot.list shows only the projects that had a switch.
export const useProjects = () =>
  useResource(
    'runbooks:autopilot',
    async (signal) => {
      const { projects } = await read<ProjectList>('project.list', {}, signal)
      return Promise.all(
        projects.map((p) => read<AutopilotStatus>('autopilot.get', { project: p.identifier }, signal)),
      )
    },
    { store: true, mirror: true, poke: true },
  )

const STATES: Record<AutopilotStatus['state'], { state: StatusKind; word: string }> = {
  on: { state: 'run', word: 'Autopilot on' },
  paused: { state: 'wait', word: 'Autopilot paused' },
  off: { state: 'idle', word: 'Autopilot off' },
}

const START = [
  { value: 'slot', label: 'When a slot frees' },
  { value: 'ciPassed', label: 'After the one above passes CI' },
  { value: 'done', label: 'After the one above is done' },
  { value: 'tonight', label: 'Tonight from 22:00' },
]
const AFTER = [
  { value: 'ship', label: 'A passed plan goes on to Ship' },
  { value: 'stop', label: 'A passed plan waits for me' },
]
const SLOTS = [1, 2, 3, 4].map((n) => ({ value: String(n), label: n === 1 ? '1 slot' : `${n} slots` }))
const PAUSES = [
  ['1h', 'for 1 hour'],
  ['4h', 'for 4 hours'],
  ['until tomorrow', 'until tomorrow'],
  ['until mon', 'until Monday'],
] as const

type Rules = { queue?: { startWhen?: string; afterPlan?: string } }

export function ProjectQueues() {
  const projects = useProjects()
  const { book } = useSettings('projects')
  const [open, setOpen] = useState<string>()
  const settings = (book.data.value?.value.settings ?? {}) as Record<string, Rules>
  const run = async (id: string, args: object) => {
    await act(id, args)
    await Promise.all([projects.reload(), book.reload()])
  }
  return (
    <Section
      title="Queue and autopilot of each project"
      end={
        canWrite.value &&
        !!projects.data.value?.length &&
        (projects.data.value.some((p) => p.allPausedUntil) ? (
          <Button small onClick={() => void run('autopilot.resumeAll', {})}>
            Resume all
          </Button>
        ) : (
          <Menu
            trigger={
              <Button small icon="down">
                Pause all
              </Button>
            }
            items={PAUSES.map(([spec, label]) => ({
              label: `Pause all ${label}`,
              run: () => void run('autopilot.pauseAll', { for: spec }),
            }))}
          />
        ))
      }
    >
      <Loaded of={projects} empty={(list) => (list.length ? undefined : 'Track a project first.')}>
        {(list) => (
          <Lines label="Queue and autopilot of each project" block>
            {list.map((p) => {
              const rules = settings[p.project]?.queue
              return (
                <Line
                  key={p.project}
                  title={p.name ?? p.project}
                  sub={
                    <Status state={STATES[p.state].state}>
                      {STATES[p.state].word}
                      {p.busy ? ` · ${p.busy} busy` : ''}
                      {p.needsYou?.length
                        ? ` · ${p.needsYou.length} need${p.needsYou.length === 1 ? 's' : ''} you`
                        : ''}
                    </Status>
                  }
                >
                  <Select
                    aria-label={`Slots of ${p.project}`}
                    disabled={!canWrite.value}
                    value={String(p.slots)}
                    options={SLOTS}
                    onChange={(e) =>
                      void run('queue.setSlots', { project: p.project, slots: Number(e.currentTarget.value) })
                    }
                  />
                  <Select
                    aria-label={`Start rule of the queue of ${p.project}`}
                    disabled={!canWrite.value}
                    value={rules?.startWhen || 'slot'}
                    options={START}
                    onChange={(e) =>
                      void run('queue.setRules', { project: p.project, startWhen: e.currentTarget.value })
                    }
                  />
                  <Select
                    aria-label={`After a plan of ${p.project}`}
                    disabled={!canWrite.value}
                    value={rules?.afterPlan || 'ship'}
                    options={AFTER}
                    onChange={(e) =>
                      void run('queue.setRules', { project: p.project, afterPlan: e.currentTarget.value })
                    }
                  />
                  <Button small aria-label={`Autopilot of ${p.project}`} onClick={() => setOpen(p.project)}>
                    Autopilot
                  </Button>
                </Line>
              )
            })}
          </Lines>
        )}
      </Loaded>
      {open && <AutopilotDialog project={open} onClose={() => setOpen(undefined)} />}
    </Section>
  )
}

function AutopilotDialog({ project, onClose }: { project: string; onClose(): void }) {
  const status = useResource(
    `runbooks:autopilot:${project}`,
    (signal) => read<AutopilotStatus>('autopilot.get', { project }, signal),
    { store: true, mirror: true, poke: true },
  )
  const projects = useProjects()
  const run = async (id: string, args: object = {}) => {
    await act(id, { project, ...args })
    await Promise.all([status.reload(), projects.reload()])
  }
  const turn = async (on: boolean) => {
    if (on) {
      const preview = await read<AutopilotPreview>('autopilot.preview', { project }).catch(() => undefined)
      const first = preview?.order.map((o) => o.key).join(', ')
      const yes = await ask({
        title: `Turn autopilot on for ${project}?`,
        body:
          preview?.refusal ??
          `It plans, ships and merges on the home, and never pushes.${first ? ` It starts with ${first}.` : ''}`,
        yes: 'Turn on',
      })
      if (!yes) return
    }
    await run('autopilot.set', { on })
  }
  return (
    <Dialog title={`Autopilot of ${project}`} onClose={onClose}>
      <Loaded of={status}>
        {(st) => (
          <div class="stack">
            <Status state={STATES[st.state].state}>{STATES[st.state].word}</Status>
            {st.note && <p class="s m">{st.note}</p>}
            {st.ask?.state === 'waits' && (
              <div class="note">
                <Status state="you">{st.ask.agent} asks to turn autopilot on</Status>
                {canWrite.value &&
                  (['yes', 'no', 'always'] as const).map((answer) => (
                    <Button key={answer} small onClick={() => void run('autopilot.answer', { answer })}>
                      {{ yes: 'Yes', no: 'No', always: 'Always' }[answer]}
                    </Button>
                  ))}
              </div>
            )}
            <Switch
              label="Autopilot"
              checked={st.state !== 'off'}
              disabled={!canWrite.value}
              onChange={(on) => void turn(on)}
            />
            <Switch
              label="Agents turn it on with no question"
              checked={!!st.agentsMay}
              disabled={!canWrite.value}
              onChange={(on) => void run('autopilot.agents', { on })}
            />
            <SettingRow label="A plan that passes its review">
              {(control) => (
                <Select
                  {...control}
                  value={st.plans ?? 'auto'}
                  options={[
                    { value: 'auto', label: 'Goes on to Ship' },
                    { value: 'review', label: 'Waits for me' },
                  ]}
                  onChange={(e) => void run('autopilot.set', { on: false, plans: e.currentTarget.value })}
                />
              )}
            </SettingRow>
            {canWrite.value && st.state !== 'off' && (
              <div class="f wrap">
                {st.state === 'paused' ? (
                  <Button small onClick={() => void run('autopilot.resume')}>
                    Resume
                  </Button>
                ) : (
                  PAUSES.map(([spec, label]) => (
                    <Button key={spec} small onClick={() => void run('autopilot.pause', { for: spec })}>
                      Pause {label}
                    </Button>
                  ))
                )}
              </div>
            )}
          </div>
        )}
      </Loaded>
      <div class="f end">
        <Button kind="ghost" onClick={onClose}>
          Close
        </Button>
      </div>
    </Dialog>
  )
}

const QUIET = [5, 10, 15, 30, 60].map((n) => ({ value: String(n), label: `${n} minutes` }))

export function QueueRules() {
  const { book, set } = useSettings('agents')
  return (
    <Section title="Queue">
      <SettingsBody of={book} page="runbooks">
        {({ value }) => (
          <div class="fm">
            <SettingRow label="AI checks on quiet sessions" help="Ask me shows a card. Auto acts at once.">
              {(control) => (
                <Select
                  {...control}
                  value={(value.aiMode as string) || 'ask'}
                  options={[
                    { value: 'off', label: 'Off' },
                    { value: 'ask', label: 'Ask me' },
                    { value: 'auto', label: 'Auto' },
                  ]}
                  onChange={(e) => void set({ aiMode: e.currentTarget.value })}
                />
              )}
            </SettingRow>
            <SettingRow label="Quiet after" help="A session with no output this long gets a check.">
              {(control) => (
                <Select
                  {...control}
                  value={String(value.quietMinutes ?? 10)}
                  options={QUIET}
                  onChange={(e) => void set({ quietMinutes: Number(e.currentTarget.value) })}
                />
              )}
            </SettingRow>
            <Text
              label="Add to the queue by label"
              help="A tracker label that adds the item to the queue."
              value={(value.startLabel as string) ?? ''}
              onSave={(startLabel) => void set({ startLabel })}
            />
            <Text
              label="Add to the queue by assignee"
              help="A tracker user that adds the item to the queue."
              value={(value.botUser as string) ?? ''}
              onSave={(botUser) => void set({ botUser })}
            />
          </div>
        )}
      </SettingsBody>
    </Section>
  )
}

// A text field of the book. Enter or a move of the focus saves it.
function Text({
  label,
  help,
  value,
  onSave,
}: {
  label: string
  help: string
  value: string
  onSave(v: string): void
}) {
  const draft = useDraft(value)
  return (
    <SettingRow label={label} help={help}>
      {(control) => (
        <TextInput {...control} {...draft} onChange={(e) => onSave(e.currentTarget.value.trim())} />
      )}
    </SettingRow>
  )
}

const WAITS = [
  { value: '15', label: '15 minutes' },
  { value: '60', label: '1 hour' },
  { value: '1440', label: '1 day' },
  { value: '10080', label: '1 week' },
]

type CleanupValue = { auto: boolean; waitMinutes: number; onlyOurs: boolean; runHooks: boolean }

export function Cleanup() {
  const { book, set } = useSettings('agents')
  return (
    <Section title="Finished worktrees">
      <SettingsBody of={book} page="runbooks">
        {({ value }) => {
          const c = value.cleanup as CleanupValue
          return (
            <div class="fm">
              <p class="s m">
                A worktree is safe to remove when its item is finished, no agent works in it, and it has no
                change that is not merged.
              </p>
              <Switch
                label="Remove finished worktrees automatically"
                checked={c.auto}
                disabled={!canWrite.value}
                onChange={(auto) => void set({ 'cleanup.auto': auto })}
              />
              <SettingRow label="Wait after the item is finished">
                {(control) => (
                  <Select
                    {...control}
                    value={String(c.waitMinutes)}
                    options={WAITS}
                    onChange={(e) => void set({ 'cleanup.waitMinutes': Number(e.currentTarget.value) })}
                  />
                )}
              </SettingRow>
              <Switch
                label="Only worktrees that OverSire started"
                checked={c.onlyOurs}
                disabled={!canWrite.value}
                onChange={(onlyOurs) => void set({ 'cleanup.onlyOurs': onlyOurs })}
              />
              <Switch
                label="Run the repo archive hooks"
                checked={c.runHooks}
                disabled={!canWrite.value}
                onChange={(runHooks) => void set({ 'cleanup.runHooks': runHooks })}
              />
            </div>
          )
        }}
      </SettingsBody>
    </Section>
  )
}

export function Areas() {
  return (
    <Section title="Feature areas">
      <p class="s m">
        The Planner proposes code areas from the imports of each repository. It needs a cloud account, and
        only paths leave the machine.
      </p>
      {canWrite.value && (
        <div>
          <Button onClick={() => void act('area.scan', {})}>Scan imports</Button>
        </div>
      )}
    </Section>
  )
}

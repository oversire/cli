import { signal } from '@preact/signals'
import type { ComponentChildren } from 'preact'
import { useEffect, useState } from 'preact/hooks'
import { errorText, get } from '../../api/client'
import { resource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { CIFailuresAnswer, CIRunView, CIWorkflows } from '../../api/wire/ci'
import type { VerifyRun } from '../../api/wire/verify-run'
import { current, setQuery } from '../../shell/router'
import { Button } from '../../ui/Button'
import { Dialog } from '../../ui/Dialog'
import { Field } from '../../ui/Field'
import { Loaded } from '../../ui/Loaded'
import { Select } from '../../ui/Select'
import { Switch } from '../../ui/Switch'
import { TextArea } from '../../ui/TextArea'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { act, copyText, startAgain, write } from './actions'
import { ciRuns, sessions, useData, verifyRuns } from './data'
import { ciFix, type Fix, hasSession, verifyFix } from './fix'
import { repoName, verifyItem } from './model'

type Shown =
  | { kind: 'fix'; fix: Fix }
  | { kind: 'workflow'; repo?: string }
  | { kind: 'approve'; run: CIRunView }

const shown = signal<Shown | undefined>(undefined)

export const showWorkflow = (repo?: string) => {
  shown.value = repo ? { kind: 'workflow', repo } : { kind: 'workflow' }
}

export const showApprove = (run: CIRunView) => {
  shown.value = { kind: 'approve', run }
}

export const showNewVerify = (run = '') => setQuery({ new: run })

export const fixVerify = (run: VerifyRun) => {
  shown.value = { kind: 'fix', fix: verifyFix(run) }
}

// The names of the failed jobs come from the daemon first.
export async function fixCI(run: CIRunView): Promise<void> {
  try {
    const answer = await get<CIFailuresAnswer>(`/v1/ci/runs/${encodeURIComponent(run.id)}/failures`, {
      query: { repo: run.repo, attempt: run.attempt },
    })
    shown.value = { kind: 'fix', fix: ciFix(run, answer.failures) }
  } catch (err) {
    toast({ title: 'OverSire cannot read the failures', body: errorText(err), state: 'warn' })
    shown.value = { kind: 'fix', fix: ciFix(run, []) }
  }
}

function close(): void {
  shown.value = undefined
}

function Foot({ children, onClose = close }: { children: ComponentChildren; onClose?(): void }) {
  return (
    <div class="f end run-foot">
      <Button kind="ghost" onClick={onClose}>
        Cancel
      </Button>
      {children}
    </div>
  )
}

function FixDialog({ fix }: { fix: Fix }) {
  const [text, setText] = useState(fix.text)
  const list = useData(sessions())
  const live = hasSession(list.data.value ?? [], fix.item)
  const send = () => {
    close()
    void write('The agent did not get the text', () =>
      live
        ? act('session.send', { key: fix.item, text })
        : act('session.start', { key: fix.item, note: text }),
    )
  }
  return (
    <Dialog title="Ask an agent to fix it" onClose={close} width={560}>
      <Field label="Text for the agent">
        <TextArea rows={12} value={text} onInput={(e) => setText(e.currentTarget.value)} />
      </Field>
      <p class="s m">
        {!fix.item && 'This run has no item.'}
        {fix.item && (live ? `A session works on ${fix.item}.` : `A new session starts on ${fix.item}.`)}
      </p>
      <Foot>
        <Button onClick={() => void copyText(text, 'The text is copied')}>Copy text</Button>
        {canWrite.value && (
          <Button kind="main" disabled={!fix.item || !list.data.value || !text.trim()} onClick={send}>
            {live ? 'Send to the session' : 'Start a session'}
          </Button>
        )}
      </Foot>
    </Dialog>
  )
}

// The newest ended run of each command, in its folder.
function commands(runs: VerifyRun[], chosen: string): VerifyRun[] {
  const wanted = runs.find((r) => r.id === chosen)
  const seen = new Set<string>()
  return (wanted ? [wanted, ...runs] : runs).filter((r) => {
    const item = verifyItem(r)
    if (!r.command || item.active || seen.has(item.work)) return false
    seen.add(item.work)
    return true
  })
}

function NewVerify({ chosen }: { chosen: string }) {
  const list = useData(verifyRuns())
  const [id, setId] = useState<string>()
  const [fresh, setFresh] = useState(false)
  const [full, setFull] = useState<boolean>()
  const choices = commands(list.data.value?.runs ?? [], chosen)
  const run = choices.find((r) => r.id === id) ?? choices[0]
  const end = () => setQuery({ new: undefined })
  return (
    <Dialog title="Run a Verify" onClose={end} width={560}>
      <Loaded of={list} empty={() => (run ? undefined : 'No command ran yet.')}>
        {() => (
          <>
            <Field label="Command" hint="The result counts for the files that the folder has now.">
              <Select
                value={run?.id ?? ''}
                onChange={(e) => setId(e.currentTarget.value)}
                options={choices.map((r) => ({
                  value: r.id,
                  label: `${r.command} · ${repoName(r.repo)} · ${r.fromDir ?? r.dir ?? r.machine}`,
                }))}
              />
            </Field>
            <Switch label="Fresh: do not use a saved result" checked={fresh} onChange={setFresh} />
            <Switch label="Full: run all the tests" checked={full ?? run?.full ?? false} onChange={setFull} />
          </>
        )}
      </Loaded>
      <Foot onClose={end}>
        <Button
          kind="main"
          disabled={!run}
          onClick={() => {
            if (run) void startAgain(run.id, { fresh, full: full ?? run.full })
          }}
        >
          Run
        </Button>
      </Foot>
    </Dialog>
  )
}

// One "name=value" on each line.
function inputsOf(text: string): Record<string, string> {
  return Object.fromEntries(
    text
      .split('\n')
      .filter((line) => line.includes('='))
      .map((line) => {
        const at = line.indexOf('=')
        return [line.slice(0, at).trim(), line.slice(at + 1).trim()]
      }),
  )
}

function Workflow({ first }: { first: string | undefined }) {
  const runs = useData(ciRuns())
  const repos = [...new Set((runs.data.value?.runs ?? []).flatMap((r) => r.repo ?? []))].sort()
  const [picked, setRepo] = useState(first)
  const repo = picked ?? repos[0]
  const [workflow, setWorkflow] = useState<string>()
  const [ref, setRef] = useState('main')
  const [inputs, setInputs] = useState('')
  const list = resource(
    `runs:workflows:${repo}`,
    (signal) =>
      repo ? get<CIWorkflows>('/v1/ci/workflows', { query: { repo }, signal }) : Promise.resolve(undefined),
    [],
  )
  useData(list)
  const workflows = list.data.value?.workflows ?? []
  const chosen = workflows.find((w) => w.id === workflow) ?? workflows[0]
  const start = () => {
    close()
    void write('The workflow did not start', () =>
      act('ci.dispatch', { repo, workflow: chosen?.id, ref: ref.trim(), inputs: inputsOf(inputs) }),
    )
  }
  return (
    <Dialog title="Run a workflow" onClose={close}>
      <Field label="Repository">
        <Select
          value={repo ?? ''}
          onChange={(e) => setRepo(e.currentTarget.value)}
          options={repos.map((r) => ({ value: r, label: r }))}
        />
      </Field>
      <Field label="Workflow" error={list.error.value?.message}>
        <Select
          value={chosen?.id ?? ''}
          onChange={(e) => setWorkflow(e.currentTarget.value)}
          options={workflows.map((w) => ({ value: w.id, label: w.name }))}
        />
      </Field>
      <Field label="Branch or tag">
        <TextInput value={ref} onInput={(e) => setRef(e.currentTarget.value)} />
      </Field>
      <Field label="Inputs" hint="One name=value on each line.">
        <TextArea rows={3} value={inputs} onInput={(e) => setInputs(e.currentTarget.value)} />
      </Field>
      <Foot>
        <Button kind="main" disabled={!chosen || !ref.trim()} onClick={start}>
          Run the workflow
        </Button>
      </Foot>
    </Dialog>
  )
}

function Approve({ run }: { run: CIRunView }) {
  const [environments, setEnvironments] = useState('')
  const [comment, setComment] = useState('')
  const approve = () => {
    close()
    const names = environments
      .split(',')
      .map((e) => e.trim())
      .filter(Boolean)
    void write('Not approved', () =>
      act('ci.approve', { repo: run.repo, run: run.id, environments: names, comment }),
    )
  }
  return (
    <Dialog title="Approve the deployment" onClose={close}>
      <Field label="Environments" hint="Names with a comma between them. Empty approves all that wait.">
        <TextInput value={environments} onInput={(e) => setEnvironments(e.currentTarget.value)} />
      </Field>
      <Field label="Comment">
        <TextArea rows={3} value={comment} onInput={(e) => setComment(e.currentTarget.value)} />
      </Field>
      <Foot>
        <Button kind="main" onClick={approve}>
          Approve
        </Button>
      </Foot>
    </Dialog>
  )
}

// Each Runs page has this once. A dialog goes away with its page.
export function RunDialogs() {
  useEffect(() => close, [])
  const open = shown.value
  const fresh = current.value.query.get('new')
  if (open?.kind === 'fix') return <FixDialog fix={open.fix} />
  // A browser that cannot write opens no write dialog, also from a URL.
  if (!canWrite.value) return null
  if (open?.kind === 'workflow') return <Workflow first={open.repo} />
  if (open?.kind === 'approve') return <Approve run={open.run} />
  return fresh === null ? null : <NewVerify chosen={fresh} />
}

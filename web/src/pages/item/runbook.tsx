// The Runbook tab: the runs of the item with their steps and the actions of each.
import { useState } from 'preact/hooks'
import { canWrite } from '../../api/session'
import type { RunbookRun, RunState, StepRun } from '../../api/wire/runbook'
import { type RouteProps, registry } from '../../shell/registry'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { Dialog } from '../../ui/Dialog'
import { Field } from '../../ui/Field'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { Section } from '../../ui/Section'
import { Select } from '../../ui/Select'
import { Status } from '../../ui/Status'
import type { StatusKind } from '../../ui/StatusGlyph'
import { TextArea } from '../../ui/TextArea'
import { dayTime, duration } from '../work-kit/item'
import { post, run, useRuns } from './data'
import { runActs, STEP_LOOK, type StepAct, sessionPage, stepActs, stepRows } from './model'

const RUN_LOOK: Record<RunState, { state: StatusKind; word: string }> = {
  running: { state: 'run', word: 'Runs' },
  gate: { state: 'you', word: 'Waits for your approval' },
  paused: { state: 'wait', word: 'Paused' },
  done: { state: 'pass', word: 'Done' },
  failed: { state: 'fail', word: 'Failed' },
  stopped: { state: 'stop', word: 'Stopped' },
}

const RUN_WORDS = { approve: 'Approve', pause: 'Pause', resume: 'Resume', stop: 'Stop' }
const STEP_WORDS: Record<StepAct, string> = {
  done: 'Mark done',
  pass: 'Mark as passed',
  gaps: 'Mark gaps',
  retry: 'Retry',
  skip: 'Skip',
}

const runPath = (runID: string, tail: string): `/v1/${string}` =>
  `/v1/runbook-runs/${encodeURIComponent(runID)}${tail}`

const stepPath = (runID: string, step: string, tail = '') =>
  runPath(runID, `/steps/${encodeURIComponent(step)}${tail}`)

// Retry and Skip have their own route. Each other action is a verdict.
function sendStep(runID: string, step: string, act: StepAct) {
  if (act === 'retry' || act === 'skip') return post(stepPath(runID, step, `/${act}`))
  return post(stepPath(runID, step, '/done'), { verdict: act })
}

type StepProps = { run: RunbookRun; step: StepRun; changed(): void }

function Edit({ run: of, step, changed, onClose }: StepProps & { onClose(): void }) {
  const def = of.runbook.steps.find((s) => s.id === step.step)
  const [agent, setAgent] = useState(def?.agent ?? '')
  const [prompt, setPrompt] = useState(def?.prompt ?? '')
  return (
    <Dialog title={`Change ${def?.name ?? step.step}`} width={640} onClose={onClose}>
      <form
        class="it-form"
        onSubmit={async (e) => {
          e.preventDefault()
          if (!(await post(stepPath(of.id, step.step), { agent, prompt }, 'PATCH'))) return
          changed()
          onClose()
        }}
      >
        <Field label="Agent">
          <Select
            value={agent}
            onChange={(e) => setAgent(e.currentTarget.value)}
            options={Object.keys(of.agents).map((value) => ({ value, label: value }))}
          />
        </Field>
        <Field label="Prompt">
          <TextArea rows={10} value={prompt} onInput={(e) => setPrompt(e.currentTarget.value)} />
        </Field>
        <div class="f end">
          <Button kind="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" kind="main">
            Save
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

function stepFacts(agent: string | undefined, step: StepRun): string {
  const took = step.started && step.ended ? Date.parse(step.ended) - Date.parse(step.started) : undefined
  return [
    agent,
    step.round > 1 && `round ${step.round}`,
    step.started && dayTime(step.started),
    took !== undefined && duration(took),
  ]
    .filter(Boolean)
    .join(', ')
}

function StepButtons({ run: of, step, changed, edit }: StepProps & { edit(): void }) {
  const def = of.runbook.steps.find((s) => s.id === step.step)
  const name = def?.name ?? step.step
  if (!canWrite.value || of.state === 'stopped') return null
  return (
    <>
      {stepActs(step.state, !!def?.review).map((a) => (
        <Button
          key={a}
          small
          aria-label={`${STEP_WORDS[a]}: ${name}`}
          onClick={async () => {
            if (await sendStep(of.id, step.step, a)) changed()
          }}
        >
          {STEP_WORDS[a]}
        </Button>
      ))}
      {!step.started && (
        <Button small kind="ghost" aria-label={`Change ${name}`} onClick={edit}>
          Change
        </Button>
      )}
    </>
  )
}

function Step({ run: of, step, changed }: StepProps) {
  const [editing, setEditing] = useState(false)
  const def = of.runbook.steps.find((s) => s.id === step.step)
  const look = STEP_LOOK[step.state]
  const session = step.daemonSession
  return (
    <li class="it-step">
      <div class="f it-wrap">
        <Status state={look.state}>{look.word}</Status>
        <b>{def?.name ?? step.step}</b>
        <span class="s m">{stepFacts(def?.agent, step)}</span>
        <span class="grow" />
        {session && (
          <LinkButton
            small
            kind="ghost"
            to={sessionPage(of.item.key ?? '', registry().has('item/session'), session)}
          >
            Session
          </LinkButton>
        )}
        <StepButtons run={of} step={step} changed={changed} edit={() => setEditing(true)} />
      </div>
      {step.note && <p class="s m">{step.note}</p>}
      {editing && <Edit run={of} step={step} changed={changed} onClose={() => setEditing(false)} />}
    </li>
  )
}

function Run({ run: of, changed }: { run: RunbookRun; changed(): void }) {
  const look = RUN_LOOK[of.state]
  const send = async (a: keyof typeof RUN_WORDS) => {
    const body = `The run of ${of.runbook.name} stops.`
    if (a === 'stop' && !(await ask({ title: 'Stop the run', body, yes: 'Stop', risk: true }))) return
    if (await post(runPath(of.id, `/${a}`))) changed()
  }
  return (
    <Section
      title={of.runbook.name}
      end={
        canWrite.value &&
        runActs(of.state).map((a) => (
          <Button key={a} small kind={a === 'approve' ? 'main' : 'default'} onClick={() => void send(a)}>
            {RUN_WORDS[a]}
          </Button>
        ))
      }
    >
      <p class="f it-wrap">
        <Status state={look.state}>{look.word}</Status>
        <span class="s m">started {dayTime(of.started)}</span>
        {of.reason && <span class="s">{of.reason}</span>}
      </p>
      <ol class="it-list" aria-label={`Steps of ${of.runbook.name}`}>
        {stepRows(of).map((s) => (
          <Step key={`${s.step}:${s.round}`} run={of} step={s} changed={changed} />
        ))}
      </ol>
    </Section>
  )
}

const OPEN = new Set<RunState>(['running', 'gate', 'paused'])

export function RunbookTab({ params }: RouteProps) {
  const key = params.key ?? ''
  const runs = useRuns(key)
  const changed = () => void runs.reload()
  return (
    <Loaded of={runs}>
      {(list) => (
        <div class="it-main">
          {[...list]
            .sort((a, b) => b.started.localeCompare(a.started))
            .map((r) => (
              <Run key={r.id} run={r} changed={changed} />
            ))}
          {!list.length && <p class="empty">This item has no run.</p>}
          {canWrite.value && !list.some((r) => OPEN.has(r.state)) && (
            <div>
              <Button onClick={() => void run('runbook.start', { key }, changed)}>Start a run</Button>
            </div>
          )}
        </div>
      )}
    </Loaded>
  )
}

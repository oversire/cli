// One runbook: its name and its steps with their gates. The runbook is saved whole.
import { useEffect, useRef, useState } from 'preact/hooks'
import { errorText, send } from '../../../api/client'
import { canWrite, session } from '../../../api/session'
import type { AppCallResult } from '../../../api/wire/app-call'
import type { Runbook, RunbookStep } from '../../../api/wire/runbook'
import { navigate } from '../../../shell/router'
import { ask } from '../../../ui/ask'
import { Button } from '../../../ui/Button'
import { Field } from '../../../ui/Field'
import { IconButton } from '../../../ui/IconButton'
import { Link } from '../../../ui/Link'
import { Select } from '../../../ui/Select'
import { Status } from '../../../ui/Status'
import { Switch } from '../../../ui/Switch'
import { TextArea } from '../../../ui/TextArea'
import { TextInput } from '../../../ui/TextInput'
import { changedOn } from '../frame/book'
import { act, read, write } from './api'
import { fixSteps, move, newBook, newStep, repair, sameBook } from './model'
import { useProjects } from './Queue'
import { type BookRow, useBooks } from './Runbooks'

type Saved = Runbook & { agents: string[] }
type Problem = { level: string; text: string; step?: string; fixes: string[] }

export function BookEditor({ id }: { id: string }) {
  const [opened, setOpened] = useState<Runbook>()
  const [draft, setDraft] = useState<Runbook>()
  const [agents, setAgents] = useState<string[]>([])
  const [problems, setProblems] = useState<Problem[]>()
  const [stale, setStale] = useState(false)
  const [error, setError] = useState<string>()
  const head = useRef<HTMLHeadingElement>(null)
  const isNew = id === 'new'
  const books = useBooks()

  const show = ({ agents, ...book }: Saved) => {
    setAgents(agents)
    setOpened(book)
    setDraft(book)
    setStale(false)
    setProblems(undefined)
  }
  const load = async () => {
    try {
      // A new runbook needs the agent names: each saved runbook gives them.
      const from = isNew ? (await read<BookRow[]>('runbook.list', {}))[0]?.id : id
      const saved = await read<Saved>('runbook.get', { id: from })
      if (isNew) {
        setAgents(saved.agents)
        setDraft(newBook(saved.steps[0]?.agent ?? saved.agents[0] ?? ''))
      } else show(saved)
    } catch (err) {
      setError(errorText(err))
    }
  }
  useEffect(() => void load(), [])
  const ready = draft !== undefined
  useEffect(() => {
    if (ready) head.current?.focus()
  }, [ready])

  const back = (
    <Link to="settings/runbooks" class="lk">
      All runbooks
    </Link>
  )
  if (error) {
    return (
      <>
        {back}
        <div class="note" role="alert">
          <Status state="fail">Could not load</Status>
          <span class="txt">{error}</span>
        </div>
      </>
    )
  }
  if (!draft) return <p class="empty">Loading</p>

  const off = !canWrite.value
  const dirty = !opened || !sameBook(opened, draft)
  const steps = (next: RunbookStep[]) => {
    setDraft({ ...draft, steps: repair(next) })
    setProblems(undefined)
  }

  const check = async () => {
    const answer = await write(() =>
      send<AppCallResult>('POST', '/v1/actions/runbook.validate', { args: { runbook: draft } }),
    )
    if (answer) setProblems((answer.data as { problems: Problem[] } | undefined)?.problems ?? [])
  }
  const save = async () => {
    if (isNew) {
      const answer = await act('runbook.create', { runbook: draft })
      const made = answer?.data as Runbook | undefined
      if (made) navigate(`settings/runbooks?book=${encodeURIComponent(made.id)}`, { replace: true })
      return
    }
    // A change of a different person must not get lost.
    const now = await write(() => read<Saved>('runbook.get', { id }))
    if (!now) return
    if (opened && !sameBook(now, opened)) {
      const { agents: _, ...current } = now
      setOpened(current)
      setStale(true)
      return
    }
    if (await act('runbook.update', { id, runbook: draft })) await load()
  }
  const fix = async (step: string, pick: number) => {
    if (await act('runbook.fix', { id, step, pick })) await load()
  }
  const duplicate = async () => {
    const answer = await act('runbook.create', { runbook: { ...draft, id: '', name: `${draft.name} copy` } })
    const made = answer?.data as Runbook | undefined
    if (made) navigate(`settings/runbooks?book=${encodeURIComponent(made.id)}`)
  }
  const remove = async () => {
    const yes = await ask({
      title: `Delete the runbook ${draft.name}?`,
      body: 'The projects that use it go back to Ship. Undo brings it back.',
      yes: 'Delete',
      risk: true,
    })
    if (yes && (await act('runbook.delete', { id }))) {
      await books.reload()
      navigate('settings/runbooks', { replace: true })
    }
  }

  return (
    <>
      {back}
      <h2 ref={head} tabIndex={-1}>
        {isNew ? 'New runbook' : `Runbook ${opened?.name ?? ''}`}
      </h2>
      {stale && (
        <div class="note" role="alert">
          <Status state="warn">{changedOn(session.value?.home ?? '')}</Status>
          <span class="txt">Save again to keep your text, or load the saved runbook.</span>
          <Button small onClick={() => void load()}>
            Load the saved runbook
          </Button>
        </div>
      )}
      <Field label="Name">
        <TextInput
          value={draft.name}
          disabled={off}
          onInput={(e) => setDraft({ ...draft, name: e.currentTarget.value })}
        />
      </Field>
      {draft.steps.map((step, i) => (
        <Step
          key={step.id}
          step={step}
          at={i}
          steps={draft.steps}
          agents={agents}
          off={off}
          onChange={(next) => steps(draft.steps.map((s, j) => (j === i ? next : s)))}
          onMove={(by) => steps(move(draft.steps, i, by))}
          onRemove={() => steps(draft.steps.filter((_, j) => j !== i))}
        />
      ))}
      {!off && (
        <div>
          <Button icon="plus" onClick={() => steps([...draft.steps, newStep(draft.steps, agents[0] ?? '')])}>
            Add a step
          </Button>
        </div>
      )}
      {problems && (
        <div class="stack" role="status">
          {problems.length === 0 && <Status state="pass">The runbook is valid.</Status>}
          {problems.map((p) => (
            <div key={p.text} class="note">
              <Status state={p.level === 'error' ? 'fail' : 'warn'}>
                {p.level === 'error' ? 'Error' : 'Warning'}
              </Status>
              <span class="grow">{p.text}</span>
              {!dirty &&
                !off &&
                p.fixes.map((label, pick) => (
                  <Button key={label} small onClick={() => void fix(p.step ?? '', pick)}>
                    {label}
                  </Button>
                ))}
            </div>
          ))}
        </div>
      )}
      <div class="f wrap">
        <Button onClick={() => void check()}>Check</Button>
        {!off && (
          <Button kind="main" disabled={!dirty} onClick={() => void save()}>
            Save
          </Button>
        )}
        <span class="grow" />
        {!off && !isNew && (
          <>
            <Button onClick={() => void duplicate()}>Duplicate</Button>
            <Button kind="risk" onClick={() => void remove()}>
              Delete
            </Button>
          </>
        )}
      </div>
      {!isNew && <ShipsWith id={id} off={off} />}
    </>
  )
}

function ShipsWith({ id, off }: { id: string; off: boolean }) {
  const books = useBooks()
  const projects = useProjects()
  const uses = books.data.value?.find((b) => b.id === id)?.defaultOf ?? []
  const rest = (projects.data.value ?? []).filter((p) => !uses.includes(p.project))
  const set = async (project: string) => {
    if (!project) return
    await act('runbook.setDefault', { project, id })
    await books.reload()
  }
  return (
    <div class="fm">
      <Field
        label="Ship a project with this runbook"
        hint={uses.length ? `Ships now: ${uses.join(', ')}` : 'No project ships with it.'}
      >
        <Select
          value=""
          disabled={off || rest.length === 0}
          options={[
            { value: '', label: 'Choose a project' },
            ...rest.map((p) => ({ value: p.project, label: p.name ?? p.project })),
          ]}
          onChange={(e) => {
            const project = e.currentTarget.value
            e.currentTarget.value = ''
            void set(project)
          }}
        />
      </Field>
    </div>
  )
}

type StepProps = {
  step: RunbookStep
  at: number
  steps: RunbookStep[]
  agents: string[]
  off: boolean
  onChange(step: RunbookStep): void
  onMove(by: -1 | 1): void
  onRemove(): void
}

const ROUNDS = [0, 1, 2, 3, 4, 5].map((n) => ({
  value: String(n),
  label: n === 1 ? '1 round' : `${n} rounds`,
}))

function Step({ step, at, steps, agents, off, onChange, onMove, onRemove }: StepProps) {
  const fixes = fixSteps(steps, at)
  const names = agents.includes(step.agent) ? agents : [step.agent, ...agents]
  const set = (change: Partial<RunbookStep>) => onChange({ ...step, ...change })
  const label = `step ${at + 1}, ${step.name}`
  const review = step.review
  return (
    <fieldset class="step">
      <legend>
        Step {at + 1}: {step.name}
      </legend>
      <div class="f wrap">
        <Field label="Step name">
          <TextInput value={step.name} disabled={off} onInput={(e) => set({ name: e.currentTarget.value })} />
        </Field>
        <Field label="Agent">
          <Select
            value={step.agent}
            disabled={off}
            options={names.map((a) => ({ value: a, label: a }))}
            onChange={(e) => set({ agent: e.currentTarget.value })}
          />
        </Field>
        <span class="grow" />
        {!off && (
          <>
            <IconButton
              small
              icon="up"
              label={`Move up ${label}`}
              disabled={at === 0}
              onClick={() => onMove(-1)}
            />
            <IconButton
              small
              icon="down"
              label={`Move down ${label}`}
              disabled={at === steps.length - 1}
              onClick={() => onMove(1)}
            />
            <IconButton
              small
              icon="x"
              label={`Delete ${label}`}
              disabled={steps.length === 1}
              onClick={onRemove}
            />
          </>
        )}
      </div>
      <Field
        label="Prompt"
        hint="{done} is the command that ends the step. {key}, {title} and {url} name the item."
      >
        <TextArea
          value={step.prompt}
          disabled={off}
          onInput={(e) => set({ prompt: e.currentTarget.value })}
        />
      </Field>
      <Switch
        label="Gate: wait for me before this step"
        checked={!!step.pauseBefore}
        disabled={off || at === 0}
        onChange={(pauseBefore) => set({ pauseBefore })}
      />
      <Switch
        label="Gate: this step is a review"
        checked={!!review}
        disabled={off || (!review && fixes.length === 0)}
        onChange={(on) =>
          onChange(
            on && fixes[0]
              ? { ...step, review: { fix: fixes[0].id, rounds: 2 } }
              : (({ review: _, ...rest }) => rest)(step),
          )
        }
      />
      {review && (
        <div class="f wrap">
          <Field label="Step that fixes the gaps">
            <Select
              value={review.fix}
              disabled={off}
              options={fixes.map((s) => ({ value: s.id, label: s.name }))}
              onChange={(e) => set({ review: { ...review, fix: e.currentTarget.value } })}
            />
          </Field>
          <Field label="Fix rounds">
            <Select
              value={String(review.rounds)}
              disabled={off}
              options={ROUNDS}
              onChange={(e) => set({ review: { ...review, rounds: Number(e.currentTarget.value) } })}
            />
          </Field>
        </div>
      )}
    </fieldset>
  )
}

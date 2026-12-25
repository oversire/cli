// The Start a run dialog. A URL gives only the values: only the button starts a run.
import { useEffect, useState } from 'preact/hooks'
import { errorText, get, send } from '../../api/client'
import { useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { AppCallResult } from '../../api/wire/app-call'
import type { ConductPreview, ConductRun } from '../../api/wire/conduct'
import type { DaemonInfo, Group } from '../../api/wire/daemon'
import { back, navigate } from '../../shell/router'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { Checkbox } from '../../ui/Checkbox'
import { Dialog } from '../../ui/Dialog'
import { Facts } from '../../ui/Facts'
import { Field } from '../../ui/Field'
import { PageHead } from '../../ui/PageHead'
import { Segmented } from '../../ui/Segmented'
import { Select } from '../../ui/Select'
import { Status } from '../../ui/Status'
import { TextArea } from '../../ui/TextArea'
import { TextInput } from '../../ui/TextInput'
import { type Form, newForm, plural, previewFacts, startArgs } from './model'

const TYPE_MS = 400 // the plan reads the tracker, so it waits for the end of the typing
const READ_MS = 10_000

type Plan = { args: string; data?: ConductPreview; error?: string }

// The plan of the args. The plan of the args before stays until the new one comes.
function usePlan(args: string): [Plan | undefined, () => void] {
  const [plan, setPlan] = useState<Plan>()
  const [turn, setTurn] = useState(0)
  useEffect(() => {
    if (!args) return
    const abort = new AbortController()
    const read = async () => {
      let next: Plan
      try {
        const query = { args }
        const answer = await get<AppCallResult>('/v1/actions/conduct.preview', {
          query,
          signal: abort.signal,
        })
        next =
          answer.status === 'ok'
            ? { args, data: answer.data as ConductPreview }
            : { args, error: answer.summary }
      } catch (err) {
        next = { args, error: errorText(err) }
      }
      if (abort.signal.aborted) return
      setPlan(next)
      const problems = next.data?.problems.length ?? 1
      announce(next.error ?? (problems ? `The plan has ${plural(problems, 'problem')}` : 'The plan is ready'))
    }
    const timer = setTimeout(() => void read(), TYPE_MS)
    return () => {
      clearTimeout(timer)
      abort.abort()
    }
  }, [args, turn])
  return [args ? plan : undefined, () => setTurn((n) => n + 1)]
}

// Opens the page of the run when the conductor made it.
function Watch({ item, id }: { item: string; id: number }) {
  const runs = useResource(
    `conduct:start:${id}`,
    (signal) => get<ConductRun[]>('/v1/runs', { query: { open: 1 }, signal }),
    { conductRun: true },
  )
  useEffect(() => {
    const timer = setInterval(() => void runs.reload(), READ_MS)
    return () => clearInterval(timer)
  }, [runs])
  const made = runs.data.value?.find((r) => r.scope.item === item)
  useEffect(() => {
    if (made) navigate(`run/conduct/${encodeURIComponent(made.id)}`, { replace: true })
  }, [made])
  return null
}

function Preview({ args, plan, retry }: { args: string; plan: Plan | undefined; retry(): void }) {
  return (
    <section class="cd-preview" aria-label="Plan of the run">
      {!args && <p class="m">Give an epic or a parent item to see the plan.</p>}
      {args && plan?.args !== args && <Status state="run">Reading the plan</Status>}
      {plan?.error && (
        <div class="f">
          <Status state="fail">No plan</Status>
          <span class="grow">{plan.error}</span>
          <Button small onClick={retry}>
            Retry
          </Button>
        </div>
      )}
      {plan?.data && <Facts items={previewFacts(plan.data)} />}
      {plan?.data && plan.data.problems.length > 0 && (
        <ul class="cd-list" aria-label="Problems">
          {plan.data.problems.map((p) => (
            <li key={p}>
              <Status state="fail">Problem</Status> {p}
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

const HINTS = {
  subagent: 'Subagents use the harness of the conductor. Use sessions to cross harnesses or machines.',
  session: 'An oversire worker session for each ticket. It can use another harness, account or machine.',
}

function StartDialog({ query }: { query: URLSearchParams }) {
  const [form, setForm] = useState(() => newForm(query))
  const set = (patch: Partial<Form>) => setForm((f) => ({ ...f, ...patch }))
  const built = startArgs(form)
  const args = built ? JSON.stringify(built) : ''
  const [plan, retry] = usePlan(args)
  const [busy, setBusy] = useState(false)
  const [refusal, setRefusal] = useState<string>()
  const [started, setStarted] = useState<{ item: string; id: number; text: string }>()
  const info = useResource('whoami', (signal) => get<DaemonInfo>('/v1/whoami', { signal }), {})
  const group = useResource('conduct:group', (signal) => get<Group>('/v1/group', { signal }), { group: true })
  const machines = group.data.value?.members.map((m) => m.machine) ?? []
  const harnesses = info.data.value?.harnesses.map((h) => h.name) ?? []
  const data = plan?.data
  const ready = plan?.args === args && data !== undefined && data.problems.length === 0
  const others = machines.filter((m) => m !== (form.machine || data?.run.machine))

  const start = async () => {
    if (!built || !data) return
    setBusy(true)
    setRefusal(undefined)
    try {
      const answer = await send<AppCallResult>('POST', '/v1/actions/conduct.start', { args: built })
      if (answer.status !== 'ok') setRefusal(answer.summary)
      else {
        setStarted({ item: data.run.scope.item, id: Date.now(), text: answer.summary })
        announce(answer.summary)
      }
    } catch (err) {
      setRefusal(errorText(err))
    }
    setBusy(false)
  }

  return (
    <Dialog title="Start a run" onClose={back} width={600}>
      <Field label="Epic or parent item" hint="An item key, or an epic as PROJECT/id.">
        <TextInput
          value={form.scope}
          placeholder="OVERSIRE-12 or OVERSIRE/4a44bd"
          autofocus={!form.scope}
          onInput={(e) => set({ scope: e.currentTarget.value })}
        />
      </Field>
      <div class="cd-pair">
        <Field label="Machine of the conductor">
          <Select
            value={form.machine}
            options={[
              { value: '', label: 'Run sessions on (default)' },
              ...machines.map((m) => ({ value: m, label: m })),
            ]}
            onChange={(e) => set({ machine: e.currentTarget.value })}
          />
        </Field>
        <Field label="Slots">
          <Select
            value={String(form.slots)}
            options={[1, 2, 3, 4, 5, 6, 7, 8].map((n) => ({ value: String(n), label: String(n) }))}
            onChange={(e) => set({ slots: Number(e.currentTarget.value) })}
          />
        </Field>
        <Field label="Conductor">
          <Select
            value={form.harness}
            options={[
              { value: '', label: 'Default of the runtime' },
              ...harnesses.map((h) => ({ value: h, label: h })),
            ]}
            onChange={(e) => set({ harness: e.currentTarget.value })}
          />
        </Field>
        <Field label="Model">
          <TextInput
            value={form.model}
            placeholder="Default"
            disabled={!form.harness}
            onInput={(e) => set({ model: e.currentTarget.value })}
          />
        </Field>
      </div>
      <div class="fld">
        <span class="s">Workers</span>
        <Segmented
          label="Workers"
          value={form.workers}
          options={[
            { value: 'subagent', label: 'Subagents' },
            { value: 'session', label: 'Sessions' },
          ]}
          onChange={(v) => set({ workers: v as Form['workers'] })}
        />
        <p class="s m">{HINTS[form.workers]}</p>
      </div>
      {form.workers === 'session' && (
        <>
          <Field label="Agent of the workers">
            <Select
              value={form.agent}
              options={[
                { value: '', label: 'Pick an agent' },
                ...(data?.agents ?? []).map((a) => ({ value: a, label: a })),
              ]}
              onChange={(e) => set({ agent: e.currentTarget.value })}
            />
          </Field>
          {others.length > 0 && (
            <fieldset class="cd-checks">
              <legend>Workers can also start on</legend>
              {others.map((m) => (
                <Checkbox
                  key={m}
                  label={m}
                  checked={form.workerMachines.includes(m)}
                  onChange={(on) =>
                    set({
                      workerMachines: on
                        ? [...form.workerMachines, m]
                        : form.workerMachines.filter((w) => w !== m),
                    })
                  }
                />
              ))}
            </fieldset>
          )}
        </>
      )}
      <Field
        label="Repos"
        hint={
          !form.repos && data?.run.repos.length
            ? `Empty: ${data.run.repos.join(', ')}`
            : 'Empty: the repos that the tickets name.'
        }
      >
        <TextInput value={form.repos} onInput={(e) => set({ repos: e.currentTarget.value })} />
      </Field>
      <div class="cd-pair">
        <Field label="Gate after a merge">
          <Select
            value={form.gateMerge}
            options={[
              { value: 'touched', label: 'After a merge that touches merged files' },
              { value: 'each', label: 'After each merge' },
              { value: 'off', label: 'Off' },
            ]}
            onChange={(e) => set({ gateMerge: e.currentTarget.value as Form['gateMerge'] })}
          />
        </Field>
        <Field label="End" hint="A local merge. Nothing is pushed.">
          <Select
            value={form.finish}
            options={[
              { value: 'merge', label: 'Full suites, then merge to main' },
              { value: 'stop', label: 'Full suites, then stop for me' },
            ]}
            onChange={(e) => set({ finish: e.currentTarget.value as Form['finish'] })}
          />
        </Field>
      </div>
      <Field label="Extra checks" hint="One REPO:CMD on each line. Gate 3 runs them.">
        <TextArea value={form.checks} onInput={(e) => set({ checks: e.currentTarget.value })} />
      </Field>
      <Preview args={args} plan={plan} retry={retry} />
      {refusal && (
        <div class="note" role="alert">
          <Status state="fail">Not started</Status>
          <span class="grow">{refusal}</span>
        </div>
      )}
      {started && (
        <div class="note">
          <Status state="run">Starting</Status>
          <span class="grow">{started.text} The run page opens when the run shows.</span>
          <Watch item={started.item} id={started.id} />
        </div>
      )}
      <p class="s m">An LLM session that follows the run playbook. It does not edit code.</p>
      <div class="f end">
        <Button kind="ghost" onClick={back}>
          {started ? 'Close' : 'Cancel'}
        </Button>
        <Button kind="main" disabled={!ready || busy || started !== undefined} onClick={() => void start()}>
          Start run
        </Button>
      </div>
    </Dialog>
  )
}

export function StartPage({ query }: { query: URLSearchParams }) {
  return (
    <div class="pg">
      <PageHead
        title="Start a run"
        crumb={[{ to: 'runs', label: 'Runs' }]}
        answer="A conductor session runs each open leaf ticket of an epic or of a parent item."
      />
      {canWrite.value ? (
        <StartDialog query={query} />
      ) : (
        <p class="note">
          This browser can read and answer only. Start a run from a browser with full access.
        </p>
      )}
    </div>
  )
}

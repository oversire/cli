// The submit dialog: the notes, a summary and a verdict go to the agent.
import { useState } from 'preact/hooks'
import { get } from '../../api/client'
import { useResource } from '../../api/resource'
import type { DaemonRuntimesPage, RuntimeAgentsPage } from '../../api/wire/daemon'
import type { ReviewDetail, Verdict } from '../../api/wire/review'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { Checkbox } from '../../ui/Checkbox'
import { Dialog } from '../../ui/Dialog'
import { Field } from '../../ui/Field'
import { Segmented } from '../../ui/Segmented'
import { Select } from '../../ui/Select'
import { Status } from '../../ui/Status'
import { TextArea } from '../../ui/TextArea'
import { toast } from '../../ui/toast'
import type { ReviewClient } from './api'
import {
  approveBlocked,
  count,
  pendingComments,
  type Sent,
  type SubmitTarget,
  sentText,
  sessionText,
  submitBody,
  submitEach,
  submitKeys,
  submitLabel,
  submitTargets,
} from './model'

// The agents that can start on this machine.
async function loadAgents(signal: AbortSignal): Promise<{ value: string; label: string }[]> {
  const { runtimes } = await get<DaemonRuntimesPage>('/v1/runtimes', { signal })
  const pages = await Promise.all(
    runtimes
      .filter((r) => r.installed && r.reachable)
      .map((r) => get<RuntimeAgentsPage>(`/v1/runtimes/${encodeURIComponent(r.id)}/agents`, { signal })),
  )
  const agents = new Map(pages.flatMap((p) => p.agents).map((a) => [a.id, a.name]))
  return [...agents].map(([value, label]) => ({ value, label }))
}

type AgentProps = { required: boolean; value: string; onChange(value: string): void }

function AgentSelect({ required, value, onChange }: AgentProps) {
  const agents = useResource('review:agents', loadAgents, {})
  const none = { value: '', label: required ? 'Choose an agent' : 'The agent of the last session' }
  return (
    <Field label="Agent of the new session" error={agents.error.value?.message}>
      <Select
        value={value}
        options={[none, ...(agents.data.value ?? [])]}
        onChange={(e) => onChange(e.currentTarget.value)}
      />
    </Field>
  )
}

type SessionsProps = { targets: SubmitTarget[]; agent: string; onAgent(agent: string): void }

// What each session does now, and the agent of a new session when one can start.
function Sessions({ targets, agent, onAgent }: SessionsProps) {
  const states = targets.map((t) => t.session?.state ?? 'none')
  return (
    <>
      <ul class="rv-targets">
        {targets.map((t) => (
          <li key={t.key} class="s">
            {targets.length > 1 && <b>{t.key}: </b>}
            {sessionText(t.session)}
          </li>
        ))}
      </ul>
      {states.some((x) => x === 'none' || x === 'ended') && (
        <AgentSelect required={states.includes('none')} value={agent} onChange={onAgent} />
      )}
    </>
  )
}

type Props = {
  detail: ReviewDetail
  client: ReviewClient
  initial?: Verdict
  onClose(): void
  onApproved: (() => void) | undefined // for code that can merge now
}

export function SubmitDialog({ detail, client, initial, onClose, onApproved }: Props) {
  const { summary: s } = detail
  const notes = pendingComments(detail.comments).length
  const [verdict, setVerdict] = useState<Verdict>(initial ?? (notes ? 'requestChanges' : 'approve'))
  const [summary, setSummary] = useState('')
  const [tracker, setTracker] = useState(false)
  const [agent, setAgent] = useState('')
  const [busy, setBusy] = useState(false)
  const [result, setResult] = useState<Sent>() // after a submit that did not all go

  const keys = result ? result.failed.map((f) => f.key) : submitKeys(detail, verdict)
  const targets = submitTargets(detail, keys)
  const asks = verdict === 'requestChanges'
  const needsAgent = asks && !agent && targets.some((t) => (t.session?.state ?? 'none') === 'none')
  const blocked = asks ? undefined : approveBlocked(detail)
  const empty = asks && !notes && !summary.trim() && !result

  const submit = async () => {
    setBusy(true)
    const done = await submitEach(keys, (key) => {
      const recorded = result?.failed.find((f) => f.key === key)?.recorded ?? false
      return client.submit(key, submitBody({ kind: s.kind, verdict, summary, tracker, agent }, recorded))
    })
    setBusy(false)
    for (const text of done.tracker)
      toast({ title: 'The tracker was not changed', body: text, state: 'warn' })
    if (done.failed.length) {
      const all = { ...done, sent: [...(result?.sent ?? []), ...done.sent] }
      setResult(all)
      return announce(sentText(all))
    }
    const said = asks ? 'The review is submitted' : 'The review is approved'
    announce(said)
    toast({ title: said, state: 'pass' })
    onClose()
    if (!asks) onApproved?.()
  }

  return (
    <Dialog title={`Submit the review of ${s.key}`} onClose={onClose} width={520}>
      <p class="s m">{notes ? `${count(notes, 'note')} not sent.` : 'No notes wait.'}</p>
      <Segmented
        label="Verdict"
        value={verdict}
        options={[
          { value: 'requestChanges', label: 'Request changes' },
          { value: 'approve', label: 'Approve' },
        ]}
        onChange={(v) => setVerdict(v as Verdict)}
      />
      <Field label="Summary">
        <TextArea value={summary} onInput={(e) => setSummary(e.currentTarget.value)} />
      </Field>
      {asks && <Sessions targets={targets} agent={agent} onAgent={setAgent} />}
      <Checkbox label="Also post the round on the tracker item" checked={tracker} onChange={setTracker} />
      {blocked && <p class="s m">{blocked}</p>}
      {empty && <p class="s m">Add a note or a summary.</p>}
      {result && (
        <p class="s" role="alert">
          <Status state="fail">{sentText(result)}</Status>
        </p>
      )}
      <div class="f end">
        <Button kind="ghost" onClick={onClose}>
          Cancel
        </Button>
        <Button
          kind="main"
          disabled={busy || needsAgent || empty || blocked !== undefined}
          onClick={() => void submit()}
        >
          {busy ? 'Submitting' : result ? 'Try again' : submitLabel(s.kind, s.mode, verdict, targets)}
        </Button>
      </div>
    </Dialog>
  )
}

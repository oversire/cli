// The submit dialog: the notes, a summary and a verdict go to the agent.
import { useState } from 'preact/hooks'
import { get } from '../../api/client'
import { type Resource, useResource } from '../../api/resource'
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
import { useDialogFocus } from './parts'

type Agent = { value: string; label: string }

// The agents that can start on this machine. A runtime that cannot list its agents adds none.
async function loadAgents(signal: AbortSignal): Promise<Agent[]> {
  const { runtimes } = await get<DaemonRuntimesPage>('/v1/runtimes', { signal })
  const pages = await Promise.allSettled(
    runtimes
      .filter((r) => r.installed && r.reachable)
      .map((r) => get<RuntimeAgentsPage>(`/v1/runtimes/${encodeURIComponent(r.id)}/agents`, { signal })),
  )
  const listed = pages.flatMap((p) => (p.status === 'fulfilled' ? p.value.agents : []))
  return [...new Map(listed.map((a) => [a.id, a.name]))].map(([value, label]) => ({ value, label }))
}

type SessionsProps = {
  targets: SubmitTarget[]
  agents: Resource<Agent[]>
  agent: string
  onAgent(agent: string): void
}

// What each session does now, and the agent of a new session when one can start.
function Sessions({ targets, agents, agent, onAgent }: SessionsProps) {
  const states = targets.map((t) => t.session?.state ?? 'none')
  const options = agents.data.value
  const none = {
    value: '',
    label: states.includes('none') ? 'Choose an agent' : 'The agent of the last session',
  }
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
        <Field
          label="Agent of the new session"
          error={agents.error.value?.message}
          {...(options?.length === 0 ? { hint: 'No runtime of this machine lists its agents.' } : {})}
        >
          <Select
            value={agent}
            options={[none, ...(options ?? [])]}
            onChange={(e) => onAgent(e.currentTarget.value)}
          />
        </Field>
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
  const agents = useResource('review:agents', loadAgents, [])
  const [busy, setBusy] = useState(false)
  const [result, setResult] = useState<Sent>() // after a submit that did not all go
  const foot = useDialogFocus(result)

  const keys = result ? result.failed.map((f) => f.key) : submitKeys(detail, verdict)
  const targets = submitTargets(detail, keys)
  const asks = verdict === 'requestChanges'
  // With no list of agents, the daemon keeps the round and tells that it cannot start a session.
  const needsAgent =
    asks &&
    !agent &&
    !agents.error.value &&
    agents.data.value?.length !== 0 &&
    targets.some((t) => (t.session?.state ?? 'none') === 'none')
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
      {asks && <Sessions targets={targets} agents={agents} agent={agent} onAgent={setAgent} />}
      <Checkbox label="Also post the round on the tracker item" checked={tracker} onChange={setTracker} />
      {blocked && <p class="s m">{blocked}</p>}
      {empty && <p class="s m">Add a note or a summary.</p>}
      {result && (
        <p class="s rv-msg" role="alert">
          <Status state="fail">{sentText(result)}</Status>
        </p>
      )}
      <div class="f end" ref={foot}>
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

// The review of an Enhance: the new text and the changes that Apply writes.
import { useState } from 'preact/hooks'
import { canWrite } from '../../api/session'
import type { EnhanceView } from '../../api/wire/intake'
import type { RouteProps } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { Button } from '../../ui/Button'
import { Checkbox } from '../../ui/Checkbox'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { Markdown } from '../../ui/Markdown'
import { PageHead } from '../../ui/PageHead'
import { Section } from '../../ui/Section'
import { StaleNote } from '../../ui/StaleNote'
import { Status } from '../../ui/Status'
import { toast } from '../../ui/toast'
import { enhanceView, read, run, useLive } from './data'
import { applyCall, type Call, changeLabel, discardCall, sides, verdictWord } from './triage'

export function Enhance({ params }: RouteProps) {
  const target = params.key ?? ''
  const read = useLive(enhanceView(target))
  const view = read.data.value
  const ticket = view && !view.intake
  const start = async () => {
    if (await run({ id: 'enhance.start', args: { item: target } })) void read.reload()
  }
  return (
    <div class="pg intake-review">
      <PageHead
        title={`Enhance ${view?.target ?? target}`}
        answer={view?.title}
        crumb={[
          ticket ? { to: `item/${view.target}`, label: view.target } : { to: 'intake', label: 'Intake' },
        ]}
      />
      <Loaded of={read}>{(v) => <Review view={v} reload={() => void read.reload()} />}</Loaded>
      {!view && read.error.value && canWrite.value && (
        <div class="f">
          <Button onClick={() => void start()}>Start Enhance</Button>
        </div>
      )}
    </div>
  )
}

type Props = { view: EnhanceView; reload(): void }

// Writes the call of a button, and leaves the page.
async function finish(view: EnhanceView, call: Call): Promise<void> {
  const done = await run(call)
  if (!done) return
  toast({ title: done.summary, state: 'pass' })
  navigate(view.intake ? 'intake' : `item/${view.target}`)
}

function Again({ view, reload }: Props) {
  const start = async () => {
    const args = { project: view.project, item: view.intake || view.target }
    if (await run({ id: 'enhance.start', args })) reload()
  }
  if (!canWrite.value) return null
  return <Button onClick={() => void start()}>Run again</Button>
}

function Review({ view, reload }: Props) {
  if (view.state === 'ready') return <Ready view={view} reload={reload} />
  if (view.state === 'running') return <Running view={view} />
  if (view.state === 'applied')
    return (
      <>
        <p>
          <Status state="pass">Applied</Status> OverSire wrote the checked changes. The original text is in
          the section "Original note".
        </p>
        <div class="f">
          <Again view={view} reload={reload} />
        </div>
      </>
    )
  return (
    <>
      <p>
        <Status state="fail">Failed</Status> {view.error}
      </p>
      {view.reply && <pre class="intake-reply">{view.reply}</pre>}
      <div class="f">
        <Again view={view} reload={reload} />
        {canWrite.value && (
          <Button kind="ghost" onClick={() => void finish(view, discardCall(view))}>
            Discard
          </Button>
        )}
      </div>
    </>
  )
}

function Running({ view }: { view: EnhanceView }) {
  const session = view.session
  return (
    <>
      <p>
        <Status state="run">Enhance runs</Status> The agent reads the code and the related items. It asks here
        when the code cannot tell.
      </p>
      <div class="f">
        {session && <Link to={`session/${encodeURIComponent(session.id)}`}>Open the session</Link>}
        {session?.question && (
          <Link to={`needs/${encodeURIComponent(session.question)}`}>Answer the question</Link>
        )}
      </div>
    </>
  )
}

function Ready({ view, reload }: Props) {
  const [unchecked, setUnchecked] = useState<ReadonlySet<string>>(new Set())
  const [busy, setBusy] = useState(false)
  const [stale, setStale] = useState(false)
  const toggle = (id: string, on: boolean) => {
    const next = new Set(unchecked)
    if (on) next.delete(id)
    else next.add(id)
    setUnchecked(next)
  }
  const checked = view.changes.some((c) => !unchecked.has(c.id))
  const { now, next } = sides(view)
  const send = async (call: Call) => {
    setBusy(true)
    // Apply writes over the text in "Now". A newer text of the ticket stops it.
    const writes =
      call.id === 'enhance.apply' &&
      view.changes.some((c) => c.kind === 'description' && !unchecked.has(c.id))
    const fresh = writes
      ? await read<EnhanceView>('enhance.show', { target: view.target }).catch(() => undefined)
      : undefined
    if (fresh && sides(fresh).now !== now) setStale(true)
    else await finish(view, call)
    setBusy(false)
  }
  return (
    <>
      <Section title={`Verdict: ${verdictWord(view.result?.verdict ?? '')}`}>
        <ul class="intake-findings">
          {view.result?.findings.map((f) => (
            <li key={f}>{f}</li>
          ))}
        </ul>
      </Section>
      {view.changes.some((c) => c.kind === 'description') && (
        <div class="intake-sides">
          <Section title="Now">
            <div class="txt">
              <Markdown text={now || 'No description.'} />
            </div>
          </Section>
          <Section title="New">
            <div class="txt">
              <Markdown text={next} />
            </div>
            <p class="s m">Then "## Original note" with the text in Now.</p>
          </Section>
        </div>
      )}
      <Section title="Changes">
        {view.changes.length === 0 && <p class="m">The result has no change to write.</p>}
        <div class="intake-changes">
          {view.changes.map((c) => (
            <div key={c.id}>
              <Checkbox
                label={changeLabel(c)}
                checked={!unchecked.has(c.id)}
                onChange={(on) => toggle(c.id, on)}
              />
              {(c.title || c.reason) && <p class="s m">{[c.title, c.reason].filter(Boolean).join(' · ')}</p>}
            </div>
          ))}
        </div>
        {!view.intake && (
          <p class="s m">Writes the checked lines. The item is already a ticket: no accept step.</p>
        )}
      </Section>
      {stale && (
        <StaleNote
          onRead={() => {
            setStale(false)
            reload()
          }}
        />
      )}
      {canWrite.value && (
        <div class="f intake-decide">
          {view.intake ? (
            <>
              <Button
                kind="main"
                disabled={busy}
                onClick={() => void send(applyCall(view, unchecked, 'accept'))}
              >
                Accept
              </Button>
              {view.queue && (
                <Button disabled={busy} onClick={() => void send(applyCall(view, unchecked, 'queue'))}>
                  Accept and queue
                </Button>
              )}
            </>
          ) : (
            <Button
              kind="main"
              disabled={busy || !checked}
              onClick={() => void send(applyCall(view, unchecked, 'apply'))}
            >
              Apply
            </Button>
          )}
          <Button kind="ghost" disabled={busy} onClick={() => void send(discardCall(view))}>
            Discard
          </Button>
        </div>
      )}
    </>
  )
}

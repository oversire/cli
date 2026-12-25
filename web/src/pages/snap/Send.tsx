import { useSignal } from '@preact/signals'
import { errorText, get } from '../../api/client'
import { useResource } from '../../api/resource'
import { canWrite, session } from '../../api/session'
import type { DaemonSessionsPage } from '../../api/wire/daemon'
import type { SnapBasket, SnapSend } from '../../api/wire/snap'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { Field } from '../../ui/Field'
import { copy } from '../../ui/LogView'
import { Section } from '../../ui/Section'
import { Select } from '../../ui/Select'
import { StatusGlyph } from '../../ui/StatusGlyph'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { download, projectKeys, sendBasket } from './api'
import { otherGuesses, whyText } from './model'

// Runs a write. A failure is a notice.
async function attempt(failed: string, run: () => Promise<unknown>) {
  try {
    await run()
  } catch (err) {
    toast({ title: failed, body: errorText(err), state: 'fail' })
  }
}

// The text and the pictures of a basket, for a place that OverSire does not reach.
export function Take({ basket, flush }: { basket: SnapBasket; flush?(): Promise<boolean> }) {
  return (
    <div class="f snap-take">
      <Button
        kind="ghost"
        small
        onClick={() =>
          void attempt('The text is not copied', async () => {
            // No wait before the copy: a browser gives the clipboard only to the click.
            await copy(basket.text ?? '')
            toast({ title: 'The text is copied', state: 'pass' })
          })
        }
      >
        Copy the text
      </Button>
      <Button
        kind="ghost"
        small
        onClick={() =>
          void attempt('The pictures did not download', async () => {
            if (flush && !(await flush())) return
            await download(basket)
          })
        }
      >
        Download the pictures
      </Button>
    </div>
  )
}

// Sends the basket. It gives false when the send did not run.
export async function deliver(id: string, body: SnapSend): Promise<boolean> {
  let done = false
  await attempt('The basket is not sent', async () => {
    const r = await sendBasket(id, body)
    done = true
    announce(r.summary)
    toast({ title: r.summary, state: r.basket.state === 'sent' ? 'pass' : 'warn' })
  })
  return done
}

type Props = {
  basket: SnapBasket
  project: string
  onProject(project: string): void
  flush(): Promise<boolean>
  reload(): Promise<void>
  query: URLSearchParams // key and session fill the fields. A URL never sends.
}

export function Send({ basket, project, onProject, flush, reload, query }: Props) {
  const busy = useSignal(false)
  const key = useSignal(query.get('key') ?? '')
  const target = useSignal(query.get('session') ?? '')
  const projects = useResource('snap.projects', projectKeys, ['state/feed'])
  const sessions = useResource(
    'snap.sessions',
    (signal) => get<DaemonSessionsPage>('/v1/sessions', { query: { schema: 3 }, signal }),
    ['state/sessions'],
  )

  async function go(body: SnapSend) {
    busy.value = true
    if ((await flush()) && (await deliver(basket.id, body))) await reload()
    busy.value = false
  }

  const keys = projects.data.value ?? []
  const options = [...new Set([project, ...keys])].filter(Boolean)
  // Only a session of the home can take a basket.
  const live = (sessions.data.value?.sessions ?? []).filter(
    (x) => x.machine === session.value?.home && x.state !== 'done' && x.state !== 'failed',
  )
  const others = otherGuesses(project, basket.shots)

  return (
    <Section title="Send">
      <div class="snap-send">
        <Field label="Project" hint={whyText(basket)}>
          <Select
            value={project}
            disabled={!canWrite.value}
            options={[{ value: '', label: 'No project' }, ...options.map((p) => ({ value: p, label: p }))]}
            onChange={(e) => onProject(e.currentTarget.value)}
          />
        </Field>
        {others.length > 0 && (
          <p class="s snap-warn">
            <StatusGlyph state="warn" label="Warning" />
            <span>A screenshot names a different project: {others.join(', ')}.</span>
          </p>
        )}
        <div class="f snap-go">
          <Button kind="main" disabled={busy.value || !project} onClick={() => void go({ to: 'intake' })}>
            Make a ticket
          </Button>
          <Button disabled={busy.value || !project} onClick={() => void go({ to: 'agent' })}>
            Send to an agent
          </Button>
        </div>
        <form
          onSubmit={(e) => {
            e.preventDefault()
            void go({ to: 'item', key: key.value.trim() })
          }}
        >
          <Field label="Key of an item">
            <TextInput value={key.value} onInput={(e) => (key.value = e.currentTarget.value)} />
          </Field>
          <Button type="submit" disabled={busy.value || !key.value.trim()}>
            Add to the item
          </Button>
        </form>
        <form
          onSubmit={(e) => {
            e.preventDefault()
            void go({ to: 'session', session: target.value })
          }}
        >
          <Field label="Session">
            <Select
              value={target.value}
              options={[
                { value: '', label: live.length ? 'Pick a session' : 'No session runs' },
                ...live.map((x) => ({ value: x.id, label: `${x.key ?? x.repo ?? x.id}, ${x.harness}` })),
              ]}
              onChange={(e) => (target.value = e.currentTarget.value)}
            />
          </Field>
          <Button type="submit" disabled={busy.value || !target.value}>
            Send to the session
          </Button>
        </form>
        <Take basket={basket} flush={flush} />
      </div>
    </Section>
  )
}

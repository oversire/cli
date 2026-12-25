// The screen of a source with no live stream: text, read each second.
import { useState } from 'preact/hooks'
import { errorText, send } from '../../api/client'
import { canWrite } from '../../api/session'
import type { SessionRow } from '../../api/wire/daemon'
import { Button } from '../../ui/Button'
import { LinkButton } from '../../ui/LinkButton'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { runtimeName } from './questionModel'
import type { SessionStream, StreamState } from './stream'
import { restart } from './useStream'

type Props = { row: SessionRow; text: string; state: StreamState; stream: SessionStream }

export function TextView({ row, text, state, stream }: Props) {
  const [line, setLine] = useState('')
  const retry = async () => {
    try {
      const path = `/v1/runtimes/${encodeURIComponent(row.runtime)}/retry` as const
      await send('POST', path, {}, { query: { machine: row.machine } })
    } catch (err) {
      toast({ title: errorText(err), state: 'fail' })
    }
    restart(stream)
  }
  const why = state.reason ? `: ${state.reason.replace(/\.$/, '')}` : ''
  return (
    <>
      <div class="note">
        <span class="grow sq-text">
          <b>{`No live stream from ${runtimeName(row.runtime)} on ${row.machine}${why}.`}</b>
          <br />
          The screen is read each second. There is no color and no cursor. Keys go as text plus Return.
        </span>
        {canWrite.value && (
          <Button small onClick={() => void retry()}>
            Retry
          </Button>
        )}
        <LinkButton small kind="ghost" to="settings/machines">
          Machine details
        </LinkButton>
      </div>
      {/* biome-ignore lint/a11y/noNoninteractiveTabindex: a region that scrolls takes the arrow keys */}
      <section class="log sq-screen" aria-label="Screen" tabIndex={0}>
        <pre>{text}</pre>
      </section>
      {state.writable ? (
        <form
          class="f sq-wrap"
          onSubmit={(e) => {
            e.preventDefault()
            stream.send({ type: 'send', text: `${line}\r` })
            setLine('')
          }}
        >
          <TextInput
            class="grow"
            aria-label="Send text"
            placeholder="Send text"
            value={line}
            onInput={(e) => setLine(e.currentTarget.value)}
          />
          <Button type="submit" kind="main">
            Send
          </Button>
          <Button icon="stop" onClick={() => stream.send({ type: 'interrupt' })}>
            Interrupt
          </Button>
        </form>
      ) : (
        state.phase === 'open' && <p class="m">View only.</p>
      )}
    </>
  )
}

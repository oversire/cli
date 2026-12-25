// The turns of a session with no terminal, and the message box.
import { useLayoutEffect, useRef, useState } from 'preact/hooks'
import type { SessionRow } from '../../api/wire/daemon'
import type { SessionTurn } from '../../api/wire/session-stream'
import { Button } from '../../ui/Button'
import { Markdown } from '../../ui/Markdown'
import { StatusGlyph, type StatusKind } from '../../ui/StatusGlyph'
import { TextArea } from '../../ui/TextArea'
import { StreamNote } from './StreamNote'
import { mergeTurns, type SessionStream } from './stream'
import { useStream } from './useStream'

const PAGE = 50
const TOOL: Record<string, StatusKind> = { running: 'run', done: 'pass', failed: 'fail' }

function Turn({ turn, agent }: { turn: SessionTurn; agent: string }) {
  const { tool } = turn
  if (tool) {
    return (
      <li class="f sq-tool">
        <StatusGlyph state={TOOL[tool.status] ?? 'idle'} label={tool.status} />
        <b>{tool.name}</b>
        <span class="m cut">{tool.summary || tool.input}</span>
      </li>
    )
  }
  const mine = turn.origin === 'overseer' ? 'OverSire' : turn.origin === 'system' ? 'System' : 'You'
  const who = turn.role === 'user' ? mine : turn.role === 'assistant' ? agent : 'System'
  return (
    <li class={`sq-turn ${turn.role}`}>
      <div class="s m">{who}</div>
      <Markdown text={turn.text} />
    </li>
  )
}

function MessageBox({ stream }: { stream: SessionStream }) {
  const [text, setText] = useState('')
  const post = () => {
    if (!text.trim()) return
    stream.send({ type: 'send', text })
    setText('')
  }
  return (
    <form
      class="f top wrap"
      onSubmit={(e) => {
        e.preventDefault()
        post()
      }}
    >
      <TextArea
        class="grow sq-message"
        aria-label="Write to the agent"
        placeholder="Write to the agent"
        rows={2}
        value={text}
        onInput={(e) => setText(e.currentTarget.value)}
        onKeyDown={(e) => {
          if (e.key !== 'Enter' || e.shiftKey || e.isComposing) return
          e.preventDefault()
          post()
        }}
      />
      <Button type="submit" kind="main">
        Send
      </Button>
      <Button icon="stop" onClick={() => stream.send({ type: 'interrupt' })}>
        Stop turn
      </Button>
    </form>
  )
}

export function Chat({ row }: { row: SessionRow }) {
  const [turns, setTurns] = useState<SessionTurn[]>([])
  const [shown, setShown] = useState(PAGE)
  const { state, stream } = useStream(row, 'chat', {
    turns: (next) => setTurns((old) => mergeTurns(old, next)),
  })
  // The list follows the last turn only while the user is at its end.
  const list = useRef<HTMLOListElement>(null)
  const atEnd = useRef(true)
  useLayoutEffect(() => {
    const el = list.current
    if (el && atEnd.current) el.scrollTop = el.scrollHeight
  }, [turns])
  return (
    <div class="sq-view">
      <StreamNote state={state} />
      <ol
        ref={list}
        class="sq-turns"
        aria-label="Turns"
        // biome-ignore lint/a11y/noNoninteractiveTabindex: a region that scrolls takes the arrow keys
        tabIndex={0}
        onScroll={(e) => {
          const el = e.currentTarget
          atEnd.current = el.scrollHeight - el.scrollTop - el.clientHeight < 40
        }}
      >
        {turns.length > shown && (
          <li>
            <Button small kind="ghost" onClick={() => setShown(shown + PAGE)}>
              Show earlier
            </Button>
          </li>
        )}
        {turns.slice(-shown).map((turn) => (
          <Turn key={turn.seq} turn={turn} agent={row.agent} />
        ))}
      </ol>
      {state.writable ? (
        <MessageBox stream={stream} />
      ) : (
        state.phase === 'open' && <p class="m">View only. {state.reason}</p>
      )}
    </div>
  )
}

// One stream of a session, for as long as a view is mounted.
import { useEffect, useMemo, useRef, useState } from 'preact/hooks'
import { streamURL } from '../../api/client'
import { loadSession } from '../../api/session'
import type { StreamView } from '../../api/wire/session-stream'
import { announce } from '../../ui/announce'
import { SessionStream, type Sink, START, type StreamState } from './stream'

const HIDDEN_MS = 60_000

const PHASES: Record<StreamState['phase'], string> = {
  connecting: 'Connecting',
  open: 'Live',
  lost: 'Disconnected',
  ended: 'Ended',
}
export const phaseWord = (s: StreamState) =>
  s.source === 'poll' && s.phase === 'open' ? 'Text only' : PHASES[s.phase]

type Views = Partial<Pick<Sink, 'screen' | 'turns'>>

export function useStream(row: { machine: string; id: string }, view: StreamView, views: Views) {
  const [state, setState] = useState(START)
  const latest = useRef(views)
  latest.current = views
  const stream = useMemo(
    () =>
      new SessionStream(
        streamURL(`/v1/sessions/${encodeURIComponent(row.id)}/stream`, { machine: row.machine }),
        { type: 'attach', view },
        {
          change: setState,
          screen: (data, reset, written) => latest.current.screen?.(data, reset, written),
          turns: (turns) => latest.current.turns?.(turns),
          revoked: () => void loadSession().catch(() => {}),
        },
      ),
    [row.machine, row.id, view],
  )
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined
    // A tab that is hidden for 60 s closes the stream.
    const seen = () => {
      clearTimeout(timer)
      if (document.hidden) timer = setTimeout(() => stream.stop(), HIDDEN_MS)
      else stream.start()
    }
    stream.start()
    document.addEventListener('visibilitychange', seen)
    return () => {
      document.removeEventListener('visibilitychange', seen)
      clearTimeout(timer)
      stream.stop()
    }
  }, [stream])
  const said = useRef(state.phase)
  useEffect(() => {
    if (said.current !== state.phase && state.phase !== 'connecting') announce(phaseWord(state))
    said.current = state.phase
  }, [state])
  return { state, stream }
}

export function restart(stream: SessionStream): void {
  stream.stop()
  stream.start()
}

// The view of a session in a terminal: live, or as text when its runtime has no live stream.
import { useEffect, useMemo, useState } from 'preact/hooks'
import type { SessionRow } from '../../api/wire/daemon'
import { Feed } from './feed'
import { LiveTerminal } from './LiveTerminal'
import { StreamNote } from './StreamNote'
import { screenText } from './stream'
import { TextView } from './TextView'
import { useStream } from './useStream'

export function TerminalView({ row }: { row: SessionRow }) {
  const feed = useMemo(() => new Feed(), [row.machine, row.id])
  const { state, stream } = useStream(row, 'terminal', { screen: feed.write })
  const [text, setText] = useState('')
  useEffect(() => {
    if (state.source !== 'poll') return
    feed.to((data, reset, written) => {
      setText((old) => (reset ? '' : old) + screenText(data))
      written()
    })
    return () => feed.to(undefined)
  }, [feed, state.source])
  return (
    <div class="sq-view">
      <StreamNote state={state} />
      {state.source === 'poll' && <TextView row={row} text={text} state={state} stream={stream} />}
      {state.source === 'stream' && <LiveTerminal state={state} stream={stream} feed={feed} />}
    </div>
  )
}

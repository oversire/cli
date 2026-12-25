// The view of a session in a terminal.
import { useState } from 'preact/hooks'
import type { SessionRow } from '../../api/wire/daemon'
import { StreamNote } from './StreamNote'
import { screenText } from './stream'
import { TextView } from './TextView'
import { useStream } from './useStream'

export function TerminalView({ row }: { row: SessionRow }) {
  const [text, setText] = useState('')
  const { state, stream } = useStream(row, 'terminal', {
    screen: (data, reset, written) => {
      setText((old) => (reset ? '' : old) + screenText(data))
      written()
    },
  })
  return (
    <div class="sq-view">
      <StreamNote state={state} />
      {state.source === 'poll' && <TextView row={row} text={text} state={state} stream={stream} />}
    </div>
  )
}

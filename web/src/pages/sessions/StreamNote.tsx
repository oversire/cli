// The line over a view when the stream is not live.
import { Status } from '../../ui/Status'
import type { StatusKind } from '../../ui/StatusGlyph'
import type { StreamState } from './stream'
import { phaseWord } from './useStream'

const MARKS: Record<StreamState['phase'], StatusKind> = {
  connecting: 'wait',
  open: 'run',
  lost: 'warn',
  ended: 'stop',
}

export function StreamNote({ state }: { state: StreamState }) {
  return (
    <div class="f sq-wrap s">
      <Status state={MARKS[state.phase]}>{phaseWord(state)}</Status>
      <span class="m">{state.ended || state.error}</span>
    </div>
  )
}

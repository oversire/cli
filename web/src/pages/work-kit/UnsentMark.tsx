import { Status } from '../../ui/Status'

// The mark of a value that the tracker does not have yet.
export function UnsentMark({ tracker, class: more }: { tracker: string; class?: string }) {
  return (
    <Status state="queue" class={more ? `s open-mark ${more}` : 's open-mark'}>
      Not in {tracker} yet
    </Status>
  )
}

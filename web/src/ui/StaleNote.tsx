import { Button } from './Button'
import { Status } from './Status'

// The ticket has a newer text than the text that the person holds.
export function StaleNote({ onRead }: { onRead(): void }) {
  return (
    <div class="note" role="alert">
      <Status state="warn">This ticket changed. Read it again.</Status>
      <span class="s m">Your text stays here.</span>
      <Button small onClick={onRead}>
        Read again
      </Button>
    </div>
  )
}

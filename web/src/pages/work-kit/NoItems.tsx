// The empty state of a list of items.
import { paletteOpen } from '../../shell/Palette'
import { Button } from '../../ui/Button'

// With a filter text, the search can still find the ticket: it also has the older done items.
export function NoItems({ text }: { text: string }) {
  return (
    <div class="empty">
      <p>No items.</p>
      {text.trim() && <Button onClick={() => (paletteOpen.value = text)}>Search all tickets</Button>}
    </div>
  )
}

import { signal } from '@preact/signals'
import { Button } from './Button'
import { Dialog } from './Dialog'

type Ask = { title: string; body: string; yes: string; risk?: boolean }

const asked = signal<(Ask & { end(yes: boolean): void }) | undefined>(undefined)

// Asks the user before an action. A second question answers the first one with no.
export function ask(o: Ask): Promise<boolean> {
  asked.peek()?.end(false)
  return new Promise((done) => {
    asked.value = {
      ...o,
      end: (yes) => {
        asked.value = undefined
        done(yes)
      },
    }
  })
}

export function AskHost() {
  const a = asked.value
  if (!a) return null
  return (
    <Dialog title={a.title} onClose={() => a.end(false)} width={440}>
      <p class="m">{a.body}</p>
      <div class="f end">
        <Button kind="ghost" onClick={() => a.end(false)}>
          Cancel
        </Button>
        <Button kind={a.risk ? 'risk' : 'main'} onClick={() => a.end(true)}>
          {a.yes}
        </Button>
      </div>
    </Dialog>
  )
}

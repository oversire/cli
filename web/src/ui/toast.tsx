import { signal } from '@preact/signals'
import { Button } from './Button'
import { IconButton } from './IconButton'
import { StatusGlyph, type StatusKind } from './StatusGlyph'

type Toast = {
  title: string
  body?: string
  state?: StatusKind
  actions?: { label: string; run(): void }[]
}

const MAX = 3
const SHOWN_MS = 6000
const shown = signal<(Toast & { id: number })[]>([])
let next = 0

function close(id: number): void {
  shown.value = shown.peek().filter((t) => t.id !== id)
}

// A toast with actions stays until the user ends it.
export function toast(o: Toast): void {
  const id = next++
  shown.value = [...shown.peek(), { ...o, id }].slice(-MAX)
  if (!o.actions) setTimeout(() => close(id), SHOWN_MS)
}

export function Toasts() {
  return (
    <section class="toasts" aria-live="polite" aria-label="Notices">
      {shown.value.map((t) => (
        <div key={t.id} class="pop toast">
          {t.state && <StatusGlyph state={t.state} />}
          <div class="grow">
            <b>{t.title}</b>
            {t.body && <div class="s m">{t.body}</div>}
            {t.actions && (
              <div class="f acts">
                {t.actions.map((a, i) => (
                  <Button
                    key={a.label}
                    small
                    kind={i ? 'default' : 'main'}
                    onClick={() => {
                      close(t.id)
                      a.run()
                    }}
                  >
                    {a.label}
                  </Button>
                ))}
              </div>
            )}
          </div>
          <IconButton small icon="x" label="Close" onClick={() => close(t.id)} />
        </div>
      ))}
    </section>
  )
}

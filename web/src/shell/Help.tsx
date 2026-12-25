import { signal } from '@preact/signals'
import { Button } from '../ui/Button'
import { Dialog } from '../ui/Dialog'
import { formatKeys, isMac } from './keys'
import { pageCommands, registry } from './registry'

export const helpOpen = signal(false)

// Each registered key.
export function Help() {
  if (!helpOpen.value) return null
  const close = () => {
    helpOpen.value = false
  }
  const commands = new Map([...pageCommands.value, ...registry().commands].map((c) => [c.id, c]))
  const rows = [
    ...[...commands.values()].flatMap((c) => (c.keys ? [[c.title, formatKeys(c.keys, isMac())]] : [])),
    ['Next or previous row', '↓ ↑'],
    ['Open the row', '↵'],
  ]
  return (
    <Dialog title="Keys" width={560} onClose={close}>
      <dl class="keys">
        {rows.map(([title, keys]) => (
          <div key={title}>
            <dt>{title}</dt>
            <dd>
              <kbd>{keys}</kbd>
            </dd>
          </div>
        ))}
      </dl>
      <p class="s m">
        A key with one letter does not run while you type in a field. Back and forward are the keys of the
        browser.
      </p>
      <div class="f end">
        <Button onClick={close}>Close</Button>
      </div>
    </Dialog>
  )
}

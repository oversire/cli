// Small parts that more than one view of the desk draws.
import { errorText } from '../../api/client'
import { buttonClass } from '../../ui/Button'
import { Icon } from '../../ui/Icon'
import { copy } from '../../ui/LogView'
import { toast } from '../../ui/toast'
import { isLoopback } from './model'

export async function copyText(text: string, done: string): Promise<void> {
  try {
    await copy(text)
    toast({ title: done, state: 'pass' })
  } catch (err) {
    toast({ title: errorText(err), state: 'fail' })
  }
}

export function ArborLink({ url, label }: { url: string; label: string }) {
  return (
    <a
      class={buttonClass('default', true)}
      href={url}
      target="_blank"
      rel="noopener noreferrer"
      title={isLoopback(url) ? undefined : 'Needs your Tailscale network'}
    >
      <Icon name="link" />
      {label}
    </a>
  )
}

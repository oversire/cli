import { errorText, send } from '../api/client'
import { session } from '../api/session'
import type { OpenInRequest } from '../api/wire/open-in'
import { Button } from './Button'
import { toast } from './toast'

async function openIn(request: OpenInRequest): Promise<void> {
  try {
    await send('POST', '/v1/open-in', request)
  } catch (err) {
    toast({ title: 'The folder did not open', body: errorText(err), state: 'fail' })
  }
}

// Opens a folder of this daemon in a program. Only a browser on its machine can start a program.
export function OpenIn({ target }: { target: Omit<OpenInRequest, 'in'> }) {
  if (!session.value?.local) return null
  return (
    <>
      <Button small onClick={() => void openIn({ ...target, in: 'finder' })}>
        Show in Finder
      </Button>
      <Button small onClick={() => void openIn({ ...target, in: 'terminal' })}>
        Open in Terminal
      </Button>
    </>
  )
}

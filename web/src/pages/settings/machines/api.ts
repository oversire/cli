// The calls of the machines page and of the runbooks page. The daemon answers each action with a status and a line.
import { errorText, get, send } from '../../../api/client'
import type { AppCallResult } from '../../../api/wire/app-call'
import { toast } from '../../../ui/toast'

function done(answer: AppCallResult): AppCallResult {
  if (answer.status !== 'ok') throw new Error(answer.summary)
  return answer
}

// The data of a read action.
export async function read<T>(id: string, args: object, signal?: AbortSignal): Promise<T> {
  const answer = await get<AppCallResult>(`/v1/actions/${id}`, {
    query: { args: JSON.stringify(args) },
    ...(signal && { signal }),
  })
  return done(answer).data as T
}

// Runs a write. A failure gives a toast and no value.
export async function write<T>(run: () => Promise<T>, title?: string): Promise<T | undefined> {
  try {
    const out = await run()
    if (title) toast({ title, state: 'pass' })
    return out
  } catch (err) {
    toast({ title: 'Not saved', body: errorText(err), state: 'fail' })
    return undefined
  }
}

// Runs a write action. The toast is the line of the answer.
export async function act(id: string, args: object): Promise<AppCallResult | undefined> {
  return write(async () => {
    const answer = done(await send<AppCallResult>('POST', `/v1/actions/${id}`, { args }))
    const [title = '', ...rest] = answer.summary.split('\n')
    toast({ title, state: 'pass', ...(rest.length > 0 && { body: rest.join(' ') }) })
    return answer
  })
}

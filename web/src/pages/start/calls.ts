// The calls of the action table that the dialog and the tab use.
import { ApiError, errorText, get, send } from '../../api/client'
import type { AppCallResult } from '../../api/wire/app-call'
import { toast } from '../../ui/toast'

export const act = (id: string, args: object) => send<AppCallResult>('POST', `/v1/actions/${id}`, { args })

// A read that did not run is an ApiError with its text.
export async function read<T>(id: string, args: object = {}, signal?: AbortSignal): Promise<T> {
  const query = { args: JSON.stringify(args) }
  const r = await get<AppCallResult>(`/v1/actions/${id}`, signal ? { query, signal } : { query })
  if (r.status !== 'ok') throw new ApiError(409, r.summary, r)
  return r.data as T
}

// Runs an action and shows its answer as a notice. It gives false when the action did not run.
export async function run(id: string, args: object): Promise<boolean> {
  try {
    const r = await act(id, args)
    const ok = r.status === 'ok'
    toast({ title: r.summary, state: ok ? 'pass' : 'fail' })
    return ok
  } catch (err) {
    toast({ title: errorText(err), state: 'fail' })
    return false
  }
}

export async function base64(file: File): Promise<string> {
  const url = await new Promise<string>((done, fail) => {
    const reader = new FileReader()
    reader.onload = () => done(String(reader.result))
    reader.onerror = () => fail(new Error(`${file.name} did not load.`))
    reader.readAsDataURL(file)
  })
  return url.slice(url.indexOf(',') + 1)
}

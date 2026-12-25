// The reads and writes of the pages of this part. Each call is a route that also has a command.
import { ApiError, errorText, get, send } from '../../../api/client'
import { type Resource, useResource } from '../../../api/resource'
import { session } from '../../../api/session'
import type { AppCallResult } from '../../../api/wire/app-call'
import type { AgentSecretList, Group } from '../../../api/wire/daemon'
import { toast } from '../../../ui/toast'
import { changedOn } from '../frame/book'

// A write of a record changes "state/feed". A new fact of a machine changes "state/group".
const ON = ['state/store', 'state/group', 'state/feed'] as const

export function useGet<T>(path: `/v1/${string}`): Resource<T> {
  return useResource(path, (signal) => get<T>(path, { signal }), ON)
}

// The data of a read action.
export async function readAction<T>(id: string, args?: object, signal?: AbortSignal): Promise<T> {
  const answer = await get<AppCallResult>(`/v1/actions/${id}`, {
    query: args ? { args: JSON.stringify(args) } : {},
    ...(signal && { signal }),
  })
  if (answer.status !== 'ok') throw new Error(answer.summary)
  return answer.data as T
}

export function useAction<T>(id: string): Resource<T> {
  return useResource(`action:${id}`, (signal) => readAction<T>(id, undefined, signal), ON)
}

export async function runAction(id: string, args: object = {}): Promise<string> {
  const answer = await send<AppCallResult>('POST', `/v1/actions/${id}`, { args })
  if (answer.status !== 'ok') throw new Error(answer.summary)
  return answer.summary
}

// The secrets that are set, with no value. A machine with no group has no secret store.
export function useSecrets(): Resource<AgentSecretList> {
  return useResource(
    '/v1/agent-secrets',
    (signal) =>
      get<AgentSecretList>('/v1/agent-secrets', { signal }).catch((err) => {
        if (err instanceof ApiError && err.status === 409) return { secrets: [] }
        throw err
      }),
    ON,
  )
}

// The machines of the group. A machine with no group has none.
export function useMachines(): string[] {
  const group = useResource(
    '/v1/group:machines',
    (signal) => get<Group>('/v1/group', { signal }).catch(() => undefined),
    ['state/group'],
  )
  return group.data.value?.members.map((m) => m.machine) ?? []
}

const home = () => session.peek()?.home ?? 'the home machine'

// The record changed after the form opened it.
export class Conflict extends Error {
  constructor() {
    super(changedOn(home()))
  }
}

export function failure(err: unknown): string {
  // The daemon gives the current value when the revision of the body is old.
  if (err instanceof ApiError && err.status === 409 && (err.body as { current?: unknown })?.current) {
    return changedOn(home())
  }
  return errorText(err)
}

// Runs a write, then reads again. The result is the text of the failure, for a form that stays open.
export async function write(
  done: string,
  run: () => Promise<unknown>,
  ...reads: Resource<unknown>[]
): Promise<string | undefined> {
  let failed: string | undefined
  try {
    await run()
    if (done) toast({ title: done, state: 'pass' })
  } catch (err) {
    failed = failure(err)
  }
  await Promise.all(reads.map((r) => r.reload()))
  return failed
}

// A write of one control or button: a failure is a toast too.
export async function act(
  done: string,
  run: () => Promise<unknown>,
  ...reads: Resource<unknown>[]
): Promise<boolean> {
  const failed = await write(done, run, ...reads)
  if (failed) toast({ title: 'Not saved', body: failed, state: 'fail' })
  return !failed
}

type Whole<T> = {
  path: `/v1/${string}`
  opened: T | undefined // undefined: a new record
  pick(answer: unknown): T
  body: unknown
  taken: string // the text when a new record has a name that is in use
}

// A record is sent whole. It is read again before the save: a change since the form opened is a conflict.
export async function saveWhole<T>({ path, opened, pick, body, taken }: Whole<T>): Promise<void> {
  const now = await get<unknown>(path).then(pick, (err) => {
    if (err instanceof ApiError && err.status === 404) return undefined
    throw err
  })
  if (JSON.stringify(now) !== JSON.stringify(opened)) {
    throw opened ? new Conflict() : new Error(taken)
  }
  await send('PUT', path, body)
}

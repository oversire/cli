// The reads of the session pages, their clock and their actions.
import { useEffect, useRef, useState } from 'preact/hooks'
import { ApiError, get, send } from '../../api/client'
import { type Resource, resource } from '../../api/resource'
import type { AppCallResult } from '../../api/wire/app-call'
import type { Group, MachineSessions, QuestionRow } from '../../api/wire/daemon'

const POLL_MS = 5000

// read runs a read action. A refusal is an ApiError with the text of the action.
export async function read<T>(id: string, args: object = {}, signal?: AbortSignal): Promise<T> {
  const out = await get<AppCallResult>(`/v1/actions/${id}`, {
    query: { args: JSON.stringify(args) },
    ...(signal && { signal }),
  })
  if (out.status !== 'ok') throw new ApiError(200, out.summary)
  return out.data as T
}

// act runs a write action.
export async function act(id: string, args: object): Promise<AppCallResult> {
  const out = await send<AppCallResult>('POST', `/v1/actions/${id}`, { args })
  if (out.status !== 'ok') throw new ApiError(200, out.summary, out)
  return out
}

const changes = {
  poke: true,
  store: true,
  event: (frame: Record<string, unknown>) =>
    /^(wait|question|session)\./.test((frame.event as { kind?: string } | undefined)?.kind ?? ''),
} as const

export const sessionList = () =>
  resource('sessions.list', (signal) => read<MachineSessions>('session.list', {}, signal), changes)

export const questionList = () =>
  resource(
    'sessions.questions',
    (signal) => read<{ questions: QuestionRow[] }>('question.list', { all: true }, signal),
    changes,
  )

// A daemon with no group gives an error: there is no other machine.
const group = () =>
  resource('sessions.group', (signal) => get<Group>('/v1/group', { signal }).catch(() => null), {
    group: true,
  })

export function useData<T>(r: Resource<T>): Resource<T> {
  useEffect(() => r.use(), [r])
  return r
}

// The home gets no frame for another machine. Thus a visible page reads again each 5 s.
export function usePoll(...lists: Resource<unknown>[]): void {
  const others = (useData(group()).data.value?.members.length ?? 0) > 1
  const latest = useRef(lists)
  latest.current = lists
  useEffect(() => {
    if (!others) return
    const timer = setInterval(() => {
      if (document.visibilityState === 'visible') for (const list of latest.current) void list.reload()
    }, POLL_MS)
    return () => clearInterval(timer)
  }, [others])
}

// The time now, new each second.
export function useNow(): number {
  const [now, setNow] = useState(Date.now())
  useEffect(() => {
    const timer = setInterval(() => document.hidden || setNow(Date.now()), 1000)
    return () => clearInterval(timer)
  }, [])
  return now
}

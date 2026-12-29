import { ApiError, get, send } from '../../api/client'
import { useResource } from '../../api/resource'
import type { AgentList } from '../../api/wire/agents'
import type { AppCallResult } from '../../api/wire/app-call'
import type {
  CatchUp,
  CIDigest,
  EpicRow,
  EpicView,
  ItemList,
  ItemRow,
  ItemView,
  NeedsList,
  ProjectList,
} from '../../api/wire/work'

// The data of the actions that have no wire type.
export type Status = { id: string; name: string; group?: string; category: string; color: string }
export type Label = { id: string; name: string; color: string }
export type Person = { id: string; name: string; me: boolean }
export type Queue = {
  lanes: { project: string; slots: number; running: string[]; entries: { key: string }[] }[]
}

// Sends an action. The answer tells if it ran.
export const act = (id: string, args: object) => send<AppCallResult>('POST', `/v1/actions/${id}`, { args })

// Reads with an action. A read that did not run is an ApiError with its text.
export async function read<T>(id: string, args: object = {}, signal?: AbortSignal): Promise<T> {
  const query = { args: JSON.stringify(args) }
  const r = await get<AppCallResult>(`/v1/actions/${id}`, signal ? { query, signal } : { query })
  if (r.status !== 'ok') throw new ApiError(409, r.summary, r)
  return r.data as T
}

export type TicketHit = { key: string; title: string; status?: string; project?: string; intake?: string }

// The tickets and the intake items that have the words. The daemon reads only its own data.
export const searchTickets = (query: string, signal?: AbortSignal) =>
  read<{ items: TicketHit[]; slow?: { group: string }[] }>(
    'search.all',
    { query, loaded: true, limit: 25 },
    signal,
  )

export const ticketPath = (t: TicketHit): string =>
  (t.intake ? ['intake', t.project ?? '', t.intake] : ['item', t.key]).map(encodeURIComponent).join('/')

export const itemList = (args: object, signal?: AbortSignal) => read<ItemList>('item.list', args, signal)
export const itemView = (key: string, signal?: AbortSignal) =>
  read<ItemView>('item.get', { key, full: true }, signal)
export const projectList = (signal?: AbortSignal) => read<ProjectList>('project.list', {}, signal)
export const statuses = (project: string) => read<Status[]>('project.statuses', { project })
export const labels = (project: string) => read<Label[]>('project.labels', { project })
export const people = (project: string) => read<Person[]>('project.people', { project })
export const epicList = (args: object, signal?: AbortSignal) => read<EpicRow[]>('epic.list', args, signal)
export const epicView = (epic: string, project: string, signal?: AbortSignal) =>
  read<EpicView>('epic.show', { epic, project }, signal)
// The epic of the page "epic/:project/:id". The map of the epic reads it too.
export const useEpic = ({ project = '', id = '' }: Record<string, string>) =>
  useResource(`epic-show:${project}/${id}`, (signal) => epicView(id, project, signal), [
    'state/feed',
    'state/store',
  ])
export const queue = (signal?: AbortSignal) => read<Queue>('queue.list', {}, signal)

const at = <T>(path: `/v1/${string}`, signal?: AbortSignal) => get<T>(path, signal ? { signal } : {})

export const agents = () => at<AgentList>('/v1/agents')
export const needs = (signal?: AbortSignal) => at<NeedsList>('/v1/needs', signal)
export const catchUp = (key: string, signal?: AbortSignal) =>
  at<CatchUp>(`/v1/items/${encodeURIComponent(key)}/catch-up`, signal)
export const digest = (signal?: AbortSignal) => at<CIDigest>('/v1/ci/digest', signal)

const WEEK = 7 * 86_400_000

function day(at: Date): string {
  const two = (n: number) => String(n).padStart(2, '0')
  return `${at.getFullYear()}-${two(at.getMonth() + 1)}-${two(at.getDate())}`
}

type Items = { rows: ItemRow[]; open: number; cut: boolean }

// The open items, and the done items of the last 7 days.
async function recentItems(mine: boolean, signal: AbortSignal): Promise<Items> {
  const args = { limit: 1000, ...(mine && { assignee: 'me' }) }
  const since = day(new Date(Date.now() - WEEK))
  const [open, done] = await Promise.all([
    itemList({ ...args, group: 'todo,progress,review,blocked' }, signal),
    itemList({ ...args, group: 'done', updatedSince: since }, signal),
  ])
  return { rows: [...open.items, ...done.items], open: open.total, cut: Boolean(open.cut || done.cut) }
}

export const useItems = (mine: boolean) =>
  useResource(`work.items:${mine}`, (signal) => recentItems(mine, signal), [
    'state/feed',
    'state/sessions',
    'state/store',
  ])

export type Session = { key?: string; state: string }

export const isWorking = (s: Session) => s.state === 'working' || s.state === 'starting'

export const useSessions = () =>
  useResource(
    'work.sessions',
    async (signal) => (await read<{ sessions: Session[] }>('session.list', {}, signal)).sessions,
    ['state/sessions', 'kind/session.*', 'kind/wait.*'],
  )

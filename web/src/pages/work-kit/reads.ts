import { ApiError, get, send } from '../../api/client'
import type { AgentList } from '../../api/wire/agents'
import type { AppCallResult } from '../../api/wire/app-call'
import type {
  CatchUp,
  CIDigest,
  EpicRow,
  EpicView,
  ItemList,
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
export const queue = (signal?: AbortSignal) => read<Queue>('queue.list', {}, signal)

const at = <T>(path: `/v1/${string}`, signal?: AbortSignal) => get<T>(path, signal ? { signal } : {})

export const agents = () => at<AgentList>('/v1/agents')
export const needs = (signal?: AbortSignal) => at<NeedsList>('/v1/needs', signal)
export const catchUp = (key: string, signal?: AbortSignal) =>
  at<CatchUp>(`/v1/items/${encodeURIComponent(key)}/catch-up`, signal)
export const digest = (signal?: AbortSignal) => at<CIDigest>('/v1/ci/digest', signal)

const blobs = new Map<string, Promise<string | undefined>>()

async function blobURL(path: string): Promise<string | undefined> {
  // An <img> sends no CSRF header, so the page reads the bytes.
  const res = await fetch(path, { headers: { 'X-OverSire-CSRF': '1' } })
  return res.ok ? URL.createObjectURL(await res.blob()) : undefined
}

// The `image` of Markdown for the pictures of an item: `images` of ItemView.
export function pictures(images: Record<string, string> = {}) {
  return (src: string): Promise<string | undefined> => {
    const path = images[src]
    if (!path) return Promise.resolve(undefined)
    let url = blobs.get(path)
    if (!url) {
      url = blobURL(path)
      blobs.set(path, url)
    }
    return url
  }
}

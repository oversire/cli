// The reads of the project page. Each key starts with "project-", apart from the keys of other pages.
import { useResource } from '../../api/resource'
import type { EpicRow, ItemRow } from '../../api/wire/work'
import type { Marks } from '../work-kit/item'
import { epicList, itemList, needs, projectList, read, statuses } from '../work-kit/reads'

// The key and the loader of the dialogs of the work kit.
export const useProjects = () => useResource('project.list', projectList, ['state/feed'])

export type Plan = {
  end?: string
  critical?: string[]
  epics: { id: string; title: string; forecast: { end?: string } }[]
}

export const usePlan = (project: string) =>
  useResource(`project-plan:${project}`, (signal) => read<Plan>('epic.plan', { project }, signal), [
    'state/feed',
    'state/store',
  ])

export const useEpics = (project: string) =>
  useResource<EpicRow[]>(`project-epics:${project}`, (signal) => epicList({ project }, signal), [
    'state/feed',
  ])

export const useStates = (project: string) =>
  useResource(`project-states:${project}`, () => statuses(project), ['state/feed'])

export const useQueue = (project: string) =>
  useResource(`project-queue:${project}`, (signal) => read<Queue>('queue.list', { project }, signal), [
    'state/store',
  ])

type Queue = { lanes: { entries: { key: string; title: string }[] }[] }

const LIMIT = 200 // the most that the daemon gives

const useList = (project: string, group: string) =>
  useResource(
    `project-items:${project}:${group}`,
    (signal) => itemList({ project, group, limit: LIMIT }, signal),
    ['state/feed'],
  )

// The open items and the done items of a project. `more` says what the daemon did not send.
export function useItems(project: string) {
  const open = useList(project, 'todo,progress,review,blocked')
  const done = useList(project, 'done')
  const lists = [open.data.value, done.data.value]
  return {
    open,
    rows: lists.flatMap((l) => l?.items ?? []) as ItemRow[],
    more: lists.some((l) => l && l.total > l.items.length),
    reload: async () => {
      await Promise.all([open.reload(), done.reload()])
    },
  }
}

// What the daemon knows of the keys: who waits, what fails, which sessions run and what is queued.
export function useMarks(project: string): Marks & { sessions: ReadonlySet<string> } {
  const waits = useResource('project-needs', needs, ['state/sessions', 'kind/session.*', 'kind/wait.*'])
  const list = useResource(
    'project-sessions',
    (signal) => read<{ sessions: { key?: string; state: string }[] }>('session.list', {}, signal),
    ['state/sessions'],
  )
  const queued = useQueue(project)
  const rows = waits.data.value?.rows ?? []
  const sessions = list.data.value?.sessions ?? []
  const keys = (values: (string | undefined)[]) => new Set(values.filter((k): k is string => Boolean(k)))
  return {
    needs: keys(rows.filter((r) => r.kind !== 'runFailed').map((r) => r.key)),
    urgent: keys(rows.filter((r) => r.kind === 'runFailed').map((r) => r.key)),
    working: keys(sessions.filter((s) => s.state === 'working').map((s) => s.key)),
    queued: keys(queued.data.value?.lanes.flatMap((l) => l.entries.map((e) => e.key)) ?? []),
    cleanup: new Set(),
    sessions: keys(sessions.map((s) => s.key)),
  }
}

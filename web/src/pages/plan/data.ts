// The reads and the writes of the plan and queue pages.
import { useEffect } from 'preact/hooks'
import { ApiError, errorText, get, send } from '../../api/client'
import { useResource } from '../../api/resource'
import type { AppCallResult } from '../../api/wire/app-call'
import type { ProjectPlan, QueueView } from '../../api/wire/plan'
import { toast } from '../../ui/toast'

export async function read<T>(id: string, args: object, signal?: AbortSignal): Promise<T> {
  const query = { args: JSON.stringify(args) }
  const r = await get<AppCallResult>(`/v1/actions/${id}`, signal ? { query, signal } : { query })
  if (r.status !== 'ok') throw new ApiError(409, r.summary, r)
  return r.data as T
}

// Runs a write. A call that did not run shows its text and gives false. With `say`, a call that ran shows its
// text too.
export async function write(id: string, args: object, say = false): Promise<boolean> {
  try {
    const r = await send<AppCallResult>('POST', `/v1/actions/${id}`, { args })
    if (r.status !== 'ok') toast({ title: r.summary, state: 'fail' })
    else if (say && r.summary) toast({ title: r.summary })
    return r.status === 'ok'
  } catch (err) {
    toast({ title: errorText(err), state: 'fail' })
    return false
  }
}

// A page on plain HTTP has no navigator.clipboard.
export async function copy(text: string): Promise<void> {
  if (navigator.clipboard) await navigator.clipboard.writeText(text)
  else {
    const area = document.createElement('textarea')
    area.value = text
    document.body.append(area)
    area.select()
    const done = document.execCommand('copy')
    area.remove()
    if (!done) throw new Error()
  }
  toast({ title: 'Copied', body: text })
}

// The plan loads again each 10 s while relations are not loaded.
export function usePlan(project: string) {
  const plan = useResource(
    `plan.view:${project}`,
    (signal) => read<ProjectPlan>('project.plan', { project }, signal),
    ['state/feed', 'state/store'],
  )
  const relations = plan.data.value?.relations
  const loading = !!relations && relations.loaded < relations.total
  useEffect(() => {
    if (!loading) return
    const timer = setInterval(() => void plan.reload(), 10_000)
    return () => clearInterval(timer)
  }, [loading, plan])
  return plan
}

export const useQueues = (project?: string) =>
  useResource(
    `plan.queue:${project ?? ''}`,
    (signal) => read<QueueView>('queue.view', project ? { project } : {}, signal),
    ['state/store', 'state/feed', 'state/sessions', 'state/runs'],
  )

// The runbook that a project plans with or ships with. A daemon with no settings book gives the default.
export async function runbookOf(
  project: string,
  field: 'planRunbook' | 'runbook',
  fallback: string,
): Promise<string> {
  type Projects = { settings?: Record<string, { planRunbook?: string; runbook?: string }> }
  try {
    const shown = await read<{ sections: { projects: { value: Projects } } }>('settings.show', {
      section: 'projects',
    })
    return shown.sections.projects.value.settings?.[project]?.[field] || fallback
  } catch {
    return fallback
  }
}

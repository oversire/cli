import { useState } from 'preact/hooks'
import { useResource } from '../../api/resource'
import { canWrite, inOversire } from '../../api/session'
import type { ProjectRow } from '../../api/wire/work'
import { navigate } from '../../shell/router'
import { Button, buttonClass } from '../../ui/Button'
import { PageHead } from '../../ui/PageHead'
import { toast } from '../../ui/toast'
import { io } from '../work-kit/ItemMenu'
import { NewEpic } from '../work-kit/NewEpic'
import { NewItem } from '../work-kit/NewItem'
import { read } from '../work-kit/reads'
import { write } from '../work-kit/state'
import { Autopilot } from './autopilot'
import { usePlan, useProjects } from './data'
import { day } from './model'

function Actions({ project }: { project: ProjectRow }) {
  const [making, setMaking] = useState<'item' | 'epic'>()
  const close = () => setMaking(undefined)
  const key = project.identifier
  return (
    <>
      <Autopilot key={key} project={key} />
      {canWrite.value && (
        <>
          <Button onClick={() => setMaking('item')}>New item</Button>
          <Button onClick={() => setMaking('epic')}>New epic</Button>
        </>
      )}
      {!inOversire(project.url) && (
        <a class={buttonClass('ghost')} href={project.url} target="_blank" rel="noopener noreferrer">
          Open in the tracker
        </a>
      )}
      {making === 'item' && (
        <NewItem
          initial={{ project: key }}
          onClose={close}
          made={(item) => {
            close()
            navigate(`item/${item}`)
          }}
        />
      )}
      {making === 'epic' && (
        <NewEpic
          project={key}
          onClose={close}
          made={(p, id) => {
            close()
            navigate(`epic/${p}/${id}`)
          }}
        />
      )}
    </>
  )
}

type Available = { workspaces: { id: string; projects?: { key: string }[] }[] }

function Untracked({ projectKey }: { projectKey: string }) {
  const projects = useProjects()
  const available = useResource(
    'project-available',
    (signal) => read<Available>('project.available', {}, signal),
    ['state/feed'],
  )
  const workspace = available.data.value?.workspaces.find((w) =>
    w.projects?.some((p) => p.key === projectKey),
  )
  const track = async () => {
    const r = await write(io, 'project.track', { project: `${workspace?.id}/${projectKey}` })
    if (!r) return
    toast({ title: r.summary })
    void projects.reload()
  }
  return (
    <PageHead
      title={projectKey}
      answer={`OverSire does not track ${projectKey}.`}
      actions={
        canWrite.value &&
        workspace && (
          <Button kind="main" onClick={() => void track()}>
            Track {projectKey}
          </Button>
        )
      }
    />
  )
}

// The summary answers "when does the work end?" in its title.
export function Head({ projectKey, summary }: { projectKey: string; summary: boolean }) {
  const projects = useProjects()
  const plan = usePlan(projectKey)
  const all = projects.data.value?.projects
  const project = all?.find((p) => p.identifier === projectKey)
  if (all && !project) return <Untracked projectKey={projectKey} />
  const name = project?.name ?? projectKey
  const end = summary ? plan.data.value?.end : undefined
  const open = project && `${project.open} open ${project.open === 1 ? 'item' : 'items'}.`
  const critical = plan.data.value?.critical?.length
  return (
    <PageHead
      title={end ? `Ends on ${day(end)}` : name}
      name={name}
      {...(end && { crumb: [{ to: `project/${projectKey}`, label: name }] })}
      answer={end && critical ? `${open ?? ''} ${critical} on the critical path set this date.` : open}
      actions={project && <Actions project={project} />}
    />
  )
}

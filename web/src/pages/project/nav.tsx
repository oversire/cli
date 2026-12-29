// One entry of the sidebar for each project that is not hidden.
import { computed, effect } from '@preact/signals'
import { get } from '../../api/client'
import { useLooks } from '../../api/looks'
import { resource } from '../../api/resource'
import { canWrite, inOversire, session } from '../../api/session'
import type { ProjectLooks } from '../../api/wire/project-look'
import type { ProjectRow } from '../../api/wire/work'
import type { NavEntry } from '../../shell/registry'
import { current, href, navigate } from '../../shell/router'
import { copy } from '../../ui/LogView'
import { ProjectMark } from '../../ui/ProjectMark'
import { toast } from '../../ui/toast'
import { io } from '../work-kit/ItemMenu'
import { projectList } from '../work-kit/reads'
import { write } from '../work-kit/state'
import { byFavorite, onlyProject } from './model'

// The key and the loader of the dialogs of the work kit.
const projects = resource('project.list', projectList, ['state/feed'])
// The entries need "hidden" and "favorite". The marks read the images with useLooks.
const looks = resource('project-hidden', (signal) => get<ProjectLooks>('/v1/project-looks', { signal }), [
  'state/looks',
])

// Before the browser has access, a read gives 401.
effect(() => {
  if (!session.value) return
  const stop = [projects.use(), looks.use()]
  return () => {
    for (const release of stop) release()
  }
})

const HUES = ['var(--sky)', 'var(--org)', 'var(--pur)', 'var(--grn)', 'var(--ver)']

function Mark({ project }: { project: ProjectRow }) {
  const key = project.identifier
  const look = useLooks().data.value?.[key]
  const hue = look?.color ?? HUES[[...key].reduce((n, c) => n + c.charCodeAt(0), 0) % HUES.length] ?? ''
  // The label of the entry is the name, so the mark says nothing.
  return (
    <span aria-hidden="true" style={{ display: 'contents' }}>
      <ProjectMark
        name={project.name}
        hue={hue}
        image={look?.image}
        emoji={look?.mark === 'emoji' ? look.emoji : undefined}
      />
    </span>
  )
}

async function copyLink(path: string): Promise<void> {
  try {
    await copy(location.origin + href(path))
    toast({ title: 'Copied', state: 'pass' })
  } catch (err) {
    toast({ title: err instanceof Error ? err.message : String(err), state: 'fail' })
  }
}

const setLook = async (project: string, change: { hidden?: boolean; favorite?: boolean }) => {
  const r = await write(io, 'project.setLook', { project, ...change })
  if (r) void looks.reload()
  return Boolean(r)
}

async function hide(key: string): Promise<void> {
  if (!(await setLook(key, { hidden: true }))) return
  const undo = () => void setLook(key, { hidden: false })
  toast({ title: `${key} is hidden`, actions: [{ label: 'Undo', run: undo }] })
}

function entry(project: ProjectRow, order: number): NavEntry {
  const key = project.identifier
  const to = `project/${key}`
  const favorite = looks.data.value?.[key]?.favorite ?? false
  return {
    id: `project:${key}`,
    to,
    label: project.name,
    mark: <Mark project={project} />,
    section: 'projects',
    order,
    favorite,
    menu: [
      ...(canWrite.value
        ? [
            {
              label: favorite ? 'Remove from favorites' : 'Add to favorites',
              icon: 'star' as const,
              run: () => void setLook(key, { favorite: !favorite }),
            },
            'separator' as const,
          ]
        : []),
      {
        label: 'Only this project',
        icon: 'filter',
        run: () => navigate(onlyProject(current.peek().path, key)),
      },
      { label: 'Settings', icon: 'gear', run: () => navigate(`${to}/settings`) },
      ...(inOversire(project.url)
        ? []
        : [
            {
              label: 'Open in the tracker',
              icon: 'out' as const,
              run: () => void window.open(project.url, '_blank', 'noopener'),
            },
          ]),
      { label: 'Copy link', icon: 'link', run: () => void copyLink(to) },
      ...(canWrite.value
        ? [
            {
              label: 'Refresh',
              icon: 'refresh' as const,
              run: () => void write(io, 'project.refresh', { project: key }),
            },
            { label: 'Hide', icon: 'hide' as const, run: () => void hide(key) },
          ]
        : []),
    ],
  }
}

export const nav = computed(() =>
  byFavorite(projects.data.value?.projects ?? [], looks.data.value ?? {}).map(entry),
)

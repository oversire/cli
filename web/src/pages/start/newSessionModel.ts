// The rules of the New session dialog. The daemon reads each rule again.
import type { SessionOptions, SessionProject } from '../../api/wire/daemon'

const KEY = /^[A-Z][A-Z0-9_]*-\d+$/i

// The item key when the text is only a key, else "".
export const itemKey = (text: string): string => (KEY.test(text.trim()) ? text.trim().toUpperCase() : '')

export function projectOf(projects: SessionProject[], text: string): SessionProject | undefined {
  const t = text.trim().toLowerCase()
  return projects.find((p) => p.key.toLowerCase() === t || p.name.toLowerCase() === t)
}

export type Form = {
  project: SessionProject | undefined
  prompt: string
  files: { size: number }[]
  intake: boolean
}

const noFolder = (key: string) => `Set the folder of ${key} in the project settings.`

// session.start reads the rules of an item. The dialog tells only about the folder.
export const itemBlocker = (project: SessionProject | undefined): string | undefined =>
  project && !project.folder ? noFolder(project.key) : undefined

function projectBlocker(o: SessionOptions, f: Form): string | undefined {
  if (!o.projects.length) return 'Track a project first.'
  if (!f.project) return 'Choose a project.'
  if (f.intake && !f.project.intake) return `Intake is off for ${f.project.key}.`
  return undefined
}

const emptyBlocker = (f: Form) =>
  f.prompt.trim() || f.files.length ? undefined : 'Type a prompt or attach a file.'

// Why "Create intake" cannot run, or undefined.
export const intakeBlocker = (o: SessionOptions, f: Form): string | undefined =>
  projectBlocker(o, f) ?? emptyBlocker(f)

// Why "Start session" cannot run, or undefined.
export function blocker(o: SessionOptions, f: Form): string | undefined {
  const early = projectBlocker(o, f)
  if (early || !f.project) return early
  if (!f.project.folder) return noFolder(f.project.key)
  const size = f.files.reduce((n, file) => n + file.size, 0)
  if (!f.intake && size > o.maxBytes)
    return `Files are over ${o.maxBytes >> 20} MB. Turn on intake to send them.`
  return emptyBlocker(f)
}

// The title of an intake item with no title: the first line of the prompt, at most 80 characters.
export function titleOf(prompt: string): string {
  const line = [...(prompt.trim().split('\n')[0] ?? '').trim()]
  if (!line.length) return 'New session'
  return line.length > 80 ? `${line.slice(0, 79).join('')}…` : line.join('')
}

export function pasteName(names: string[]): string {
  let n = 1
  while (names.includes(`pasted-${n}.png`)) n++
  return `pasted-${n}.png`
}

// One file for each name and size.
export function addFiles<F extends { name: string; size: number }>(old: F[], more: F[]): F[] {
  const out = [...old]
  for (const f of more) if (!out.some((o) => o.name === f.name && o.size === f.size)) out.push(f)
  return out
}

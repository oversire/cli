import type { DaemonRuntime, Group } from '../../../api/wire/daemon'
import type { Runbook, RunbookStep } from '../../../api/wire/runbook'
import type { VerifyMachine } from '../../../api/wire/verify-run'
import type { WebSession } from '../../../api/wire/web'

export type MachineRow = {
  name: string
  here: boolean
  home: boolean
  online: boolean
  host: string
  version: string
  behind: boolean // its version is not the version of the home
  lastSeen?: string
  slots?: { used: number; total: number }
}

// The machines of the group: the roster, joined with the load that each one gives now.
export function machineRows(group: Group, loads: VerifyMachine[], here: string): MachineRow[] {
  const wanted = group.members.find((m) => m.machine === group.home)?.version
  return group.members
    .map((m) => {
      const now = loads.find((l) => l.machine === m.machine)
      const version = m.version ?? ''
      return {
        name: m.machine,
        here: m.machine === here,
        home: m.machine === group.home,
        online: m.machine === here || (now?.online ?? false),
        host: m.host,
        version,
        behind: !!wanted && !!version && version !== wanted,
        ...(m.lastSeen && { lastSeen: m.lastSeen }),
        ...(now?.load && { slots: { used: now.load.running, total: now.load.slots } }),
      }
    })
    .sort((a, b) => Number(b.home) - Number(a.home) || a.name.localeCompare(b.name))
}

export function ago(date: string, now: number): string {
  const s = Math.max(0, (now - Date.parse(date)) / 1000)
  if (s < 3600) return `${Math.max(1, Math.floor(s / 60))} min ago`
  return s < 172_800 ? `${Math.floor(s / 3600)} h ago` : `${Math.floor(s / 86400)} d ago`
}

export function onlineText(row: MachineRow, now: number): string {
  if (row.online) return 'Online'
  return row.lastSeen ? `Offline, seen ${ago(row.lastSeen, now)}` : 'Offline'
}

export function runtimeState(r: DaemonRuntime): { state: 'pass' | 'warn' | 'stop'; word: string } {
  if (!r.reachable) return { state: 'stop', word: 'Down' }
  if (r.stream?.state === 'textOnly') return { state: 'warn', word: 'Text only' }
  return { state: 'pass', word: r.stream ? 'Live' : 'Runs' }
}

// A member can take over a home that is silent for this time. The daemon refuses before it.
const RECOVER_AFTER = 15 * 60_000

// The command that a member runs when the home is lost, or undefined.
export function recoverCommand(rows: MachineRow[], here: string, now: number): string | undefined {
  const home = rows.find((r) => r.home)
  if (!home || home.here || home.online || !home.lastSeen || !rows.some((r) => r.name === here))
    return undefined
  if (now - Date.parse(home.lastSeen) < RECOVER_AFTER) return undefined
  return `oversire group recover-home --from ${home.name}`
}

// The order of the machines for tests: the saved order, then each machine that it does not name.
export function testOrder(saved: string[], machines: string[]): string[] {
  const known = saved.filter((m) => machines.includes(m))
  return [...known, ...machines.filter((m) => !known.includes(m))]
}

export function move<T>(list: T[], at: number, by: -1 | 1): T[] {
  const to = at + by
  if (to < 0 || to >= list.length) return list
  const out = [...list]
  const [item] = out.splice(at, 1)
  out.splice(to, 0, item as T)
  return out
}

// A browser that pairs, or a device of an app or a command line, has one of these words.
export const accessWord = (access: string | undefined): string =>
  access === 'full' ? 'Full access' : 'Read and answer'

export const canHome = (s: WebSession | undefined): boolean => !!s && s.local && s.machine === s.home

// The first step of a new runbook. {done} is the command that ends a step.
const FIRST_PROMPT = 'Implement {key}: {title}. The item: {url}. When the work is done, run: {done}'

export function newStep(steps: RunbookStep[], agent: string): RunbookStep {
  let n = steps.length + 1
  while (steps.some((s) => s.id === `step-${n}`)) n++
  return { id: `step-${n}`, name: `Step ${n}`, agent, prompt: FIRST_PROMPT }
}

export const newBook = (agent: string): Runbook => ({
  id: '',
  name: 'New runbook',
  steps: [{ id: 'implement', name: 'Implement', agent, prompt: FIRST_PROMPT }],
})

// The steps that a review step can send its gaps to: a later step that is not a review.
export const fixSteps = (steps: RunbookStep[], at: number): RunbookStep[] =>
  steps.slice(at + 1).filter((s) => !s.review)

// Drops each value that the daemon refuses after a move or a delete: a pause before the first step, and a
// review with no later fix step.
export function repair(steps: RunbookStep[]): RunbookStep[] {
  return steps.map((step, i) => {
    const { review, pauseBefore, ...out } = step
    return {
      ...out,
      ...(pauseBefore && i > 0 && { pauseBefore }),
      ...(review && fixSteps(steps, i).some((s) => s.id === review.fix) && { review }),
    }
  })
}

// True when two reads of a runbook have the same content. The key order of the answer does not count.
export function sameBook(a: Runbook, b: Runbook): boolean {
  const flat = (book: Runbook) =>
    JSON.stringify([
      book.name,
      book.steps.map((s) => [
        s.id,
        s.name,
        s.agent,
        s.prompt,
        !!s.pauseBefore,
        s.review?.fix,
        s.review?.rounds,
      ]),
    ])
  return flat(a) === flat(b)
}

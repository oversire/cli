// The writes of a run, and its menu. Only a click starts a write.
import { errorText, send } from '../../api/client'
import { reloadLive } from '../../api/resource'
import type { AppCallResult } from '../../api/wire/app-call'
import type { CIRunView } from '../../api/wire/ci'
import type { VerifyRun, VerifyRunAnswer } from '../../api/wire/verify-run'
import { href, navigate } from '../../shell/router'
import { ask } from '../../ui/ask'
import { copy } from '../../ui/LogView'
import type { MenuItem } from '../../ui/Menu'
import { toast } from '../../ui/toast'
import { type RunItem, verifyPath } from './model'
import { copyCommand } from './verifyText'

export async function copyText(text: string, done: string): Promise<void> {
  try {
    await copy(text)
    toast({ title: done, state: 'pass' })
  } catch {
    // The browser can refuse a copy after a call. A new click copies.
    const again = { label: 'Copy', run: () => void copyText(text, done) }
    toast({ title: 'The text is not copied', body: text, state: 'warn', actions: [again] })
  }
}

export const copyLink = (to: string) => copyText(`${location.origin}${href(to)}`, 'The link is copied')

// One write, then the data again. A failure shows as a notice.
export async function write(failed: string, call: () => Promise<string | undefined>): Promise<void> {
  try {
    const done = await call()
    if (done) toast({ title: done, state: 'pass' })
  } catch (err) {
    toast({ title: failed, body: errorText(err), state: 'fail' })
  }
  await reloadLive()
}

// The action table answers 200 also when the action fails.
export async function act(id: string, args: Record<string, unknown>): Promise<string> {
  const answer = await send<AppCallResult>('POST', `/v1/actions/${id}`, { args })
  if (answer.status !== 'ok') throw new Error(answer.summary)
  return answer.summary
}

const verifyRoute = (id: string) => `/v1/verify/runs/${encodeURIComponent(id)}` as const

export async function stopRun(run: VerifyRun): Promise<void> {
  const others = run.waiters
    ? `${run.waiters === 1 ? '1 waiter gets' : `${run.waiters} waiters get`} no result. `
    : ''
  const body = `${others}The log stays here.`
  if (!(await ask({ title: 'Stop this run?', body, yes: 'Stop the run', risk: true }))) return
  await write('The run did not stop', async () => {
    await send('POST', `${verifyRoute(run.id)}/cancel`, {})
    return 'The run is stopped'
  })
}

// Starts the command of an ended run again, and opens the new run.
export async function startAgain(id: string, flags: { fresh: boolean; full: boolean }): Promise<void> {
  await write('The run did not start', async () => {
    const answer = await send<VerifyRunAnswer>('POST', `${verifyRoute(id)}/again`, flags)
    navigate(verifyPath(answer.run.id))
    return undefined
  })
}

export const rerun = (run: CIRunView, failedOnly: boolean) =>
  write('The run did not start again', () => act('ci.rerun', { repo: run.repo, run: run.id, failedOnly }))

export const rerunJob = (run: CIRunView, job: string) =>
  write('The job did not start again', () => act('ci.rerunJob', { repo: run.repo, run: run.id, job }))

export async function cancelCI(run: CIRunView): Promise<void> {
  const body = 'GitHub stops the jobs that run now.'
  if (!(await ask({ title: 'Cancel this run?', body, yes: 'Cancel the run', risk: true }))) return
  await write('The run did not cancel', () => act('ci.cancel', { repo: run.repo, run: run.id }))
}

export const ignore = (run: CIRunView) =>
  write('The run did not change', () =>
    act('run.ignore', { repo: run.repo, runId: run.id, on: !run.ignored }),
  )

type Shown = MenuItem | false | undefined | ''

const shownItems = (items: Shown[]) => items.filter((i): i is MenuItem => Boolean(i))

const openItem = (item: string | undefined): Shown =>
  item !== undefined &&
  item !== '' && { label: `Open ${item}`, icon: 'work', run: () => navigate(`item/${item}`) }

export function ciMenu(run: CIRunView, to: string, write: boolean): MenuItem[] {
  const ended = run.status === 'completed'
  const failed = run.conclusion === 'failure'
  return shownItems([
    { label: 'Open', icon: 'right', run: () => navigate(to) },
    { label: 'Open on GitHub', icon: 'link', run: () => void window.open(run.url, '_blank', 'noopener') },
    { label: 'Copy link', icon: 'link', run: () => void copyLink(to) },
    { label: 'Copy the run ID', icon: 'copy', run: () => void copyText(run.id, 'The run ID is copied') },
    { label: 'Copy the commit', icon: 'copy', run: () => void copyText(run.sha, 'The commit is copied') },
    write && 'separator',
    write &&
      ended &&
      failed && { label: 'Re-run failed jobs', icon: 'runs', run: () => void rerun(run, true) },
    write && ended && { label: 'Re-run all jobs', icon: 'runs', run: () => void rerun(run, false) },
    write && !ended && { label: 'Cancel', icon: 'stop', risk: true, run: () => void cancelCI(run) },
    write && failed && { label: 'Explain the failure', icon: 'note', run: () => navigate(to) },
    write &&
      failed && {
        label: run.ignored ? 'Count this failure again' : 'Ignore this failure',
        icon: 'eye',
        run: () => void ignore(run),
      },
    openItem(run.item),
  ])
}

export function verifyMenu(run: VerifyRun, to: string, write: boolean): MenuItem[] {
  const ended = run.state !== 'queued' && run.state !== 'running'
  const { head } = run
  return shownItems([
    { label: 'Open', icon: 'right', run: () => navigate(to) },
    { label: 'Copy link', icon: 'link', run: () => void copyLink(to) },
    { label: 'Copy the run ID', icon: 'copy', run: () => void copyText(run.id, 'The run ID is copied') },
    head !== undefined && {
      label: 'Copy the commit',
      icon: 'copy',
      run: () => void copyText(head, 'The commit is copied'),
    },
    Boolean(run.command) && {
      label: 'Copy the command',
      icon: 'term',
      run: () => void copyText(copyCommand(run), 'The command is copied'),
    },
    write && !ended && { label: 'Stop', icon: 'stop', risk: true, run: () => void stopRun(run) },
    write &&
      ended &&
      Boolean(run.command) && {
        label: 'Run again',
        icon: 'runs',
        run: () => void startAgain(run.id, { fresh: true, full: run.full }),
      },
    openItem(run.item),
  ])
}

export function runMenu(item: RunItem, write: boolean): MenuItem[] {
  return item.ci ? ciMenu(item.ci, item.to, write) : verifyMenu(item.verify, item.to, write)
}

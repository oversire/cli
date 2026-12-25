// The writes of the shared parts, with their answers.
import type { AppCallResult } from '../../api/wire/app-call'

export type Notice = {
  title: string
  state?: 'fail'
  actions?: { label: string; run(): void }[]
}

export type WriteIO = {
  act(id: string, args: object): Promise<AppCallResult>
  ask(o: { title: string; body: string; yes: string }): Promise<boolean>
  toast(o: Notice): void
}

export type StateRef = { id: string; name: string }

// Runs an action. A call that did not run shows its text and gives undefined.
export async function write(io: WriteIO, id: string, args: object): Promise<AppCallResult | undefined> {
  try {
    const r = await io.act(id, args)
    if (r.status === 'ok') return r
    io.toast({ title: r.summary, state: 'fail' })
  } catch (err) {
    io.toast({ title: err instanceof Error ? err.message : String(err), state: 'fail' })
  }
  return undefined
}

// A parent with open sub-items does not close. The user can close them, and then the move runs again.
async function setStatus(io: WriteIO, key: string, status: string): Promise<boolean> {
  const args = { key, status }
  const first = await io.act('item.setStatus', args)
  if (first.status === 'ok') return true
  if (first.status !== 'notAllowed' || !first.summary.includes('open sub-item')) {
    io.toast({ title: first.summary, state: 'fail' })
    return false
  }
  if (!(await io.ask({ title: 'Close sub-items', body: first.summary, yes: 'Close them' }))) return false
  if (!(await write(io, 'item.closeSubItems', { key }))) return false
  return Boolean(await write(io, 'item.setStatus', args))
}

// Moves an item to a state, with "Undo".
export async function moveItem(
  io: WriteIO,
  key: string,
  from: StateRef,
  to: StateRef,
  changed: () => void,
): Promise<void> {
  try {
    if (!(await setStatus(io, key, to.id))) return
  } catch (err) {
    io.toast({ title: err instanceof Error ? err.message : String(err), state: 'fail' })
    return
  }
  changed()
  const undo = async () => {
    if (await write(io, 'item.setStatus', { key, status: from.id, force: true })) changed()
  }
  io.toast({ title: `${key} is ${to.name}`, actions: [{ label: 'Undo', run: () => void undo() }] })
}

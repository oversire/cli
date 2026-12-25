// What an act of the map does.
import { navigate } from '../../shell/router'
import { ask } from '../../ui/ask'
import { toast } from '../../ui/toast'
import { copy, runbookOf, write } from './data'
import type { MapAct } from './mapMenu'
import type { PlanModel } from './mapModel'

export type MapContext = {
  model: PlanModel
  selection: string[]
  select(keys: string[]): void
  blockerFor(key: string): void // opens the dialog
  changed(): void // reads the plan and the queue again
}

export async function runAct(act: MapAct, c: MapContext): Promise<void> {
  const { model } = c
  const project = model.plan.project
  const send = async (id: string, args: object) => {
    if (await write(id, args, true)) c.changed()
  }
  switch (act.do) {
    case 'open':
      return navigate(`item/${act.key}`)
    case 'oneSession':
      return navigate(`sessions/new?item=${act.key}`)
    case 'tracker':
      window.open(act.url, '_blank', 'noopener')
      return
    case 'plan':
      return send('runbook.start', {
        key: act.key,
        id: await runbookOf(project, 'planRunbook', 'plan'),
      })
    case 'ship':
      return send('runbook.start', { key: act.key })
    case 'queue':
      return send('queue.add', { keys: act.keys })
    case 'shipInOrder':
      return send('queue.add', { keys: act.keys, runbook: await runbookOf(project, 'runbook', 'ship') })
    case 'pin':
      return send('queue.pin', { key: act.key })
    case 'planTogether':
      return send('session.plan', { keys: act.keys })
    case 'blocker':
      return c.blockerFor(act.key)
    case 'unlink': {
      const { from, to } = act
      const body = `${from} no longer waits for ${to}.`
      if (!(await ask({ title: 'Remove the link', body, yes: 'Remove', risk: true }))) return
      // The write goes to the item of this project.
      const args = model.isOutside(from)
        ? { key: to, kind: 'blocks', other: from }
        : { key: from, kind: 'blockedBy', other: to }
      return send('item.relate', { ...args, remove: true })
    }
    case 'chain':
      return c.select(model.inOrder([...c.selection, ...act.keys.flatMap((k) => model.chain(k))]))
    case 'copy':
      return copy(act.keys.join(' ')).catch(() =>
        toast({ title: 'The browser did not copy the text.', state: 'fail' }),
      )
    case 'clear':
      return c.select([])
  }
}

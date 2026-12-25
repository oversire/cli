import { describe, expect, it } from 'vitest'
import { moveItem, type Notice, type WriteIO } from './state'

const refusal = 'A-1 has 2 open sub-items. Close them first.'

// A daemon that refuses the move while the sub-items are open.
function daemon(open: boolean, yes: boolean) {
  const calls: string[] = []
  const notices: Notice[] = []
  const io: WriteIO = {
    act: async (id, args) => {
      calls.push(`${id} ${JSON.stringify(args)}`)
      if (id === 'item.closeSubItems') open = false
      const refused = open && id === 'item.setStatus'
      return { id: '1', status: refused ? 'notAllowed' : 'ok', summary: refused ? refusal : 'ok' }
    },
    ask: async () => yes,
    toast: (n) => notices.push(n),
  }
  return { io, calls, notices }
}

const move = 'item.setStatus {"key":"A-1","status":"s2"}'
const close = 'item.closeSubItems {"key":"A-1"}'

describe('a move', () => {
  it.each([
    ['runs', false, false, [move], 'A-1 is Done'],
    ['asks to close the open sub-items', true, true, [move, close, move], 'A-1 is Done'],
    ['stops when the user says no', true, false, [move], undefined],
  ])('%s', async (_, open, yes, calls, title) => {
    const d = daemon(open, yes)
    let changed = 0
    await moveItem(d.io, 'A-1', { id: 's1', name: 'Todo' }, { id: 's2', name: 'Done' }, () => changed++)
    expect(d.calls).toEqual(calls)
    expect(d.notices[0]?.title).toBe(title)
    expect(changed).toBe(title ? 1 : 0)
  })

  it('goes back with Undo', async () => {
    const d = daemon(false, false)
    await moveItem(d.io, 'A-1', { id: 's1', name: 'Todo' }, { id: 's2', name: 'Done' }, () => {})
    d.notices[0]?.actions?.[0]?.run()
    expect(d.calls.at(-1)).toBe('item.setStatus {"key":"A-1","status":"s1","force":true}')
  })
})

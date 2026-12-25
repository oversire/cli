import { describe, expect, it } from 'vitest'
import type { SnapBasket, SnapSet, SnapShot } from '../../api/wire/snap'
import { basketWords, change, draftOf, Edit, History, nudged, rebase, Saver, span, toPicture } from './model'

const full = { x: 0, y: 0, w: 1000, h: 500 }
const size = { width: 1000, height: 500 }

const shot = (id: string, patch: Partial<SnapShot> = {}): SnapShot => ({
  id,
  kind: 'paste',
  width: 1000,
  height: 500,
  marks: [],
  addedAt: '2026-12-25T10:00:00Z',
  ...patch,
})

const basket = (revision: number, shots: SnapShot[] = []): SnapBasket => ({
  id: 'oversire-1',
  project: 'OVERSIRE',
  revision,
  state: 'open',
  createdAt: '2026-12-25T10:00:00Z',
  shots,
})

describe('areas of a picture', () => {
  it('makes a rectangle from two corners in the picture', () => {
    expect(span({ x: 300, y: 200 }, { x: -40, y: 900 }, full)).toEqual({ x: 0, y: 200, w: 300, h: 300 })
  })

  it('gives the picture pixel below the pointer, also in a crop', () => {
    const box = { left: 10, top: 20, width: 200, height: 100 }
    const crop = { x: 100, y: 50, w: 400, h: 200 }
    expect(toPicture({ x: 110, y: 70 }, box, crop)).toEqual({ x: 300, y: 150 })
  })

  it.each([
    ['ArrowRight', false, false, { x: 110, y: 100, w: 100, h: 50 }],
    ['ArrowUp', false, true, { x: 100, y: 99, w: 100, h: 50 }],
    ['ArrowDown', true, false, { x: 100, y: 100, w: 100, h: 60 }],
    ['ArrowLeft', true, false, { x: 100, y: 100, w: 90, h: 50 }],
  ])('moves or sizes a box with %s (shift %s, alt %s)', (key, shiftKey, altKey, want) => {
    expect(nudged({ x: 100, y: 100, w: 100, h: 50 }, { key, shiftKey, altKey }, full)).toEqual(want)
  })

  it('keeps a box in the picture and leaves other keys alone', () => {
    const corner = { x: 900, y: 450, w: 100, h: 50 }
    expect(nudged(corner, { key: 'ArrowRight', shiftKey: false, altKey: false }, full)).toEqual(corner)
    expect(nudged(corner, { key: 'ArrowDown', shiftKey: true, altKey: false }, full)).toEqual(corner)
    expect(nudged(corner, { key: 'Enter', shiftKey: false, altKey: false }, full)).toBeUndefined()
  })
})

describe('edits', () => {
  it('adds, names, moves and removes a box', () => {
    const [start] = draftOf([shot('s1')])
    if (!start) throw new Error('no shot')
    const two = Edit.add(Edit.add(start, { x: 1, y: 1, w: 20, h: 20 }), { x: 50, y: 50, w: 20, h: 20 })
    const named = Edit.move(Edit.label(two, 1, 'Wrong color'), 1, { x: 60, y: 60, w: 20, h: 20 })
    expect(Edit.drop(named, 0).marks).toEqual([{ rect: { x: 60, y: 60, w: 20, h: 20 }, note: 'Wrong color' }])
  })

  it('cuts the boxes with a crop, as the daemon does', () => {
    const [start] = draftOf([
      shot('s1', {
        marks: [
          { rect: { x: 10, y: 10, w: 20, h: 20 }, note: 'out' },
          { rect: { x: 190, y: 100, w: 40, h: 40 } },
        ],
      }),
    ])
    if (!start) throw new Error('no shot')
    const cropped = Edit.crop(start, size, { x: 200, y: 100, w: 300, h: 200 })
    expect(cropped.marks).toEqual([{ rect: { x: 200, y: 100, w: 30, h: 40 } }])
    expect(Edit.crop(cropped, size, { x: 0, y: 0, w: 1000, h: 500 }).crop).toBeUndefined()
  })
})

describe('undo and redo', () => {
  const start = draftOf([shot('s1')])
  const noted = (text: string) => change(start, 's1', (e) => Edit.note(e, text))

  it('makes one step of the letters of one note', () => {
    let h = new History(start).change(noted('a'), 'note:s1').change(noted('ab'), 'note:s1')
    h = h.undo()
    expect(h.now).toEqual(start)
    expect(h.canUndo).toBe(false)
    expect(h.redo().now).toEqual(noted('ab'))
  })

  it('drops the redo steps after a new change, and no change makes no step', () => {
    const h = new History(start).change(noted('a')).undo().change(noted('b'))
    expect(h.canRedo).toBe(false)
    expect(h.change(noted('b'))).toBe(h)
  })
})

describe('a newer load', () => {
  const base = [shot('s1'), shot('s2')]
  const mine = change(draftOf(base), 's1', (e) => Edit.note(e, 'mine'))

  it('keeps the edits of the user and adds the new screenshot', () => {
    const next = rebase(mine, base, [...base, shot('s3')])
    expect(next.map((e) => [e.id, e.note])).toEqual([
      ['s1', 'mine'],
      ['s2', undefined],
      ['s3', undefined],
    ])
  })

  it('takes a change of the daemon and drops a removed screenshot', () => {
    const next = rebase(mine, base, [shot('s1', { note: 'theirs' })])
    expect(next).toEqual(draftOf([shot('s1', { note: 'theirs' })]))
  })
})

describe('saves', () => {
  it('sends one at a time, each with the revision of the answer before', async () => {
    const sent: number[] = []
    let running = 0
    const saver = new Saver(3, async (body: SnapSet) => {
      expect(++running).toBe(1)
      sent.push(body.revision)
      await Promise.resolve()
      running--
      return basket(body.revision + 1)
    })
    await Promise.all([saver.save('OVERSIRE', []), saver.save('OVERSIRE', [])])
    expect(sent).toEqual([3, 4])
    expect([saver.seen(5), saver.seen(8)]).toEqual([false, true])
  })

  it('goes on after a failed save', async () => {
    let fail = true
    const saver = new Saver(1, async () => {
      if (fail) throw new Error('no')
      return basket(2)
    })
    await expect(saver.save('', [])).rejects.toThrow('no')
    fail = false
    await expect(saver.save('', [])).resolves.toEqual(basket(2))
  })
})

it('names a basket by its first note, else by a window', () => {
  const window = shot('s1', { title: 'Orders', app: 'Chrome' })
  expect(basketWords(basket(1, [window]))).toBe('Orders')
  const noted = shot('s2', { marks: [{ rect: full, note: 'Total is wrong\nby one' }] })
  expect(basketWords(basket(1, [window, noted]))).toBe('Total is wrong')
  expect(basketWords(basket(1))).toBe('No note')
})

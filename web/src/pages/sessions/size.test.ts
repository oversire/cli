import { describe, expect, it } from 'vitest'
import { fontFor, type Hold, type Lease, type SizeEvent, sizeOf, sizeStep } from './size'

const cell = { width: 7.2, height: 15 }

it('fits the columns and rows to a box', () => {
  expect(sizeOf({ width: 725, height: 460 }, cell)).toEqual({ cols: 100, rows: 30 })
  expect(sizeOf({ width: 10, height: 10 }, cell)).toEqual({ cols: 20, rows: 5 })
})

it.each([
  ['the box is wide enough', 800, 12],
  ['the text shrinks', 504, 8],
  ['half is the smallest', 100, 6],
])('%s', (_, width, font) => {
  expect(fontFor(width, cell.width, 100)).toBe(font)
})

describe('take and give back', () => {
  const desk: Lease = { holder: 'none', resizable: true, window: 1200 }
  it.each<[string, Hold, SizeEvent, Partial<Lease>, Hold, string | undefined]>([
    ['focus takes', 'none', 'focus', {}, 'focus', 'control'],
    ['focus takes from the desktop', 'none', 'focus', { holder: 'desktop' }, 'focus', 'control'],
    ['focus leaves another viewer', 'none', 'focus', { holder: 'other' }, 'none', undefined],
    ['focus on a phone', 'none', 'focus', { window: 390 }, 'none', undefined],
    ['focus with no right', 'none', 'focus', { resizable: false }, 'none', undefined],
    ['the button on a phone', 'none', 'take', { window: 390 }, 'button', 'control'],
    ['blur gives back', 'focus', 'blur', {}, 'none', 'release'],
    ['a hidden tab gives back', 'focus', 'hidden', {}, 'none', 'release'],
    ['blur keeps a size of the button', 'button', 'blur', {}, 'button', undefined],
    ['give back', 'button', 'give', {}, 'none', 'release'],
  ])('%s', (_, hold, event, at, want, send) => {
    expect(sizeStep(hold, event, { ...desk, ...at })).toEqual({ hold: want, ...(send && { send }) })
  })
})

import { describe, expect, it } from 'vitest'
import { nextIndex } from './roving'

describe('nextIndex', () => {
  const all = [false, false, false]
  const gaps = [true, false, true, false, true]
  it.each([
    ['ArrowDown', 0, all, 'y', 1],
    ['ArrowUp', 2, all, 'y', 1],
    ['ArrowRight', 0, all, 'x', 1],
    ['ArrowLeft', 1, all, 'x', 0],
    ['Home', 2, all, 'y', 0],
    ['End', 0, all, 'x', 2],
    ['ArrowDown', 2, all, 'y', undefined],
    ['ArrowUp', 0, all, 'y', undefined],
    ['ArrowRight', 0, all, 'y', undefined],
    ['ArrowDown', 0, all, 'x', undefined],
    ['Enter', 0, all, 'y', undefined],
    ['ArrowDown', 1, gaps, 'y', 3],
    ['ArrowUp', 3, gaps, 'y', 1],
    ['Home', 3, gaps, 'y', 1],
    ['End', 1, gaps, 'y', 3],
    ['ArrowDown', 3, gaps, 'y', undefined],
    ['ArrowUp', 1, gaps, 'y', undefined],
  ] as const)('%s from %i (%j, %s) goes to %s', (key, at, off, axis, want) => {
    expect(nextIndex(key, at, [...off], axis)).toBe(want)
  })
})

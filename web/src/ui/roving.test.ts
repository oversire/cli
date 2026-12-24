import { describe, expect, it } from 'vitest'
import { nextBlock, nextIndex } from './roving'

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

describe('nextBlock', () => {
  // Lane 0 has two blocks, lane 1 has none, lane 2 has two.
  const blocks = [
    { row: 0, left: 0, width: 100 },
    { row: 0, left: 200, width: 100 },
    { row: 2, left: 0, width: 20 },
    { row: 2, left: 180, width: 100 },
  ]
  it.each([
    ['ArrowRight', 0, 1],
    ['ArrowLeft', 1, 0],
    ['End', 2, 3],
    ['Home', 3, 2],
    ['ArrowDown', 1, 3],
    ['ArrowDown', 0, 2],
    ['ArrowUp', 3, 1],
    ['ArrowRight', 1, undefined],
    ['ArrowUp', 0, undefined],
    ['ArrowDown', 3, undefined],
    ['Enter', 0, undefined],
  ] as const)('%s from %i goes to %s', (key, at, want) => {
    expect(nextBlock(key, blocks, at)).toBe(want)
  })
})

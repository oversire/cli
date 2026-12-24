import { describe, expect, it } from 'vitest'
import { layoutStrip, type PlacedBlock, type StripBlock, type StripInput } from './stripLayout'

const lanes = [
  { id: 'a', label: 'A' },
  { id: 'b', label: 'B' },
]
const block = (b: Partial<StripBlock>): StripBlock => ({
  id: 'x',
  lane: 'a',
  start: 0,
  state: 'run',
  label: 'x',
  ...b,
})
// 1000 ms is 1 px.
const fixed = (blocks: StripBlock[], more: Partial<StripInput> = {}) =>
  layoutStrip({ lanes, blocks, range: { from: 100_000, to: 700_000 }, width: 600, now: 400_000, ...more })

describe('layoutStrip', () => {
  it.each<[string, Partial<StripBlock>, Partial<PlacedBlock> | undefined]>([
    ['ends at its end', { start: 200_000, end: 300_000 }, { left: 100, width: 98, size: 'full' }],
    ['ends at now while it runs', { start: 200_000 }, { left: 100, width: 198 }],
    ['is cut at the left edge', { start: 0, end: 200_000 }, { left: 0, width: 98 }],
    ['is cut at the right edge', { start: 600_000, end: 900_000 }, { left: 500, width: 98 }],
    ['is left out before the range', { start: 0, end: 50_000 }, undefined],
    ['is left out after the range', { start: 800_000, end: 900_000 }, undefined],
    ['is left out with a lane that is not there', { lane: 'z', start: 200_000 }, undefined],
    ['is small under 52 px', { start: 200_000, end: 250_000 }, { width: 48, size: 'sm' }],
    ['is very small under 24 px', { start: 200_000, end: 220_000 }, { width: 18, size: 'xs' }],
    ['never has no width', { start: 200_000, end: 200_000 }, { width: 3, size: 'xs' }],
    [
      'has a ghost up to the usual end',
      { start: 200_000, usualEnd: 450_000 },
      { ghost: { left: 300, width: 50 } },
    ],
    [
      'has a ghost up to the range edge',
      { start: 200_000, usualEnd: 900_000 },
      { ghost: { left: 300, width: 300 } },
    ],
  ])('a block %s', (_, given, want) => {
    const [got] = fixed([block(given)]).blocks
    if (want) expect(got).toMatchObject(want)
    else expect(got).toBeUndefined()
  })

  it.each<[string, Partial<StripBlock>]>([
    ['after the usual end', { start: 200_000, usualEnd: 350_000 }],
    ['when it has an end', { start: 200_000, end: 300_000, usualEnd: 500_000 }],
  ])('has no ghost %s', (_, given) => {
    expect(fixed([block(given)]).blocks[0]?.ghost).toBeUndefined()
  })

  it('keeps a lane with no block and orders the blocks by lane and start', () => {
    const got = fixed([
      block({ id: '3', lane: 'b', start: 100_000, end: 200_000 }),
      block({ id: '2', start: 500_000, end: 600_000 }),
      block({ id: '1', start: 100_000, end: 200_000 }),
    ])
    expect(got.blocks.map((b) => [b.id, b.top])).toEqual([
      ['1', 24],
      ['2', 24],
      ['3', 56],
    ])
    expect(fixed([]).lanes.map((l) => l.top)).toEqual([24, 56])
    expect(fixed([]).height).toBe(88)
  })

  it('puts the now-line at 76 % of a live range, with 3 px each second', () => {
    const got = layoutStrip({
      lanes,
      blocks: [block({ start: 1_000_000 - 10_000 })],
      range: 'live',
      width: 1000,
      now: 1_000_000,
    })
    expect(got.now).toBe(760)
    expect(got.blocks[0]).toMatchObject({ left: 730, width: 28 })
    expect(got.ticks).toEqual([1, 2, 3, 4].map((n) => ({ left: 760 - n * 180, label: `${n} min` })))
  })

  it('puts ticks on round times, 80 px apart or more', () => {
    const got = fixed([], {
      marks: [
        { at: 400_000, label: 'in' },
        { at: 900_000, label: 'out' },
      ],
    })
    expect(got.ticks.map((t) => t.left)).toEqual([20, 140, 260, 380, 500])
    expect(got.marks).toEqual([{ left: 300, label: 'in' }])
    expect(got.now).toBe(300)
    expect(fixed([], { now: 800_000 }).now).toBeUndefined()
  })

  it('places nothing before it has a width', () => {
    expect(fixed([block({ start: 200_000 })], { width: 0 })).toMatchObject({ blocks: [], ticks: [] })
  })
})

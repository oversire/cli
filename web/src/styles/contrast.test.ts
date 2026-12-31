import { describe, expect, it } from 'vitest'
import css from './tokens.css?raw'

// Each token is in one list. A new one fails the test until it is in a list.
const TEXT = ['ink', 'mute', 'grn', 'ver', 'org', 'sky', 'pur'] // 4.5:1 on each ground
const GROUNDS = ['bg', 'panel', 'raise', 'soft', 'sel']
const SHAPES = ['edge', 'focus'] // 3:1 on each ground
const SERIES = ['s0', 's1', 's2', 's3', 's4', 's5'] // 3:1 on the ground of a chart
const PAIRS = [
  ['panel', 'ink'], // the main button
  ...TEXT.flatMap((t) => [[t, 'add'] as const, [t, 'del'] as const]), // the code of a diff
] as const
const OTHER = ['line', 'add', 'del', 'shadow', 'sans', 'mono'] // no text and no control has them as its color

const root = /:root \{([^}]*)\}/.exec(css)?.[1] ?? ''
const names = [...root.matchAll(/^\s*--([\w-]+):/gm)].map((m) => m[1] ?? '')

// The colors of one token, for light and for dark.
function color(name: string, theme: 0 | 1): string {
  const pair = new RegExp(`--${name}: light-dark\\((#[0-9a-f]{6}), (#[0-9a-f]{6})\\);`, 'i').exec(root)
  const value = pair?.[theme + 1]
  if (!value) throw new Error(`--${name} has no light-dark() of two colors`)
  return value
}

function luminance(hex: string): number {
  const [r = 0, g = 0, b = 0] = [1, 3, 5].map((i) => {
    const c = Number.parseInt(hex.slice(i, i + 2), 16) / 255
    return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
  })
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

function contrast(a: string, b: string): number {
  const [hi = 0, lo = 0] = [luminance(a), luminance(b)].sort((x, y) => y - x)
  return (hi + 0.05) / (lo + 0.05)
}

const cases = [
  ...TEXT.flatMap((t) => GROUNDS.map((g) => [t, g, 4.5] as const)),
  ...SHAPES.flatMap((t) => GROUNDS.map((g) => [t, g, 3] as const)),
  ...SERIES.map((t) => [t, 'panel', 3] as const),
  ...PAIRS.map(([t, g]) => [t, g, 4.5] as const),
]

describe.each([
  ['light', 0],
  ['dark', 1],
] as const)('contrast in %s', (_, theme) => {
  it.each(cases)('--%s on --%s is %f:1 or more', (fore, ground, least) => {
    expect(contrast(color(fore, theme), color(ground, theme))).toBeGreaterThanOrEqual(least)
  })
})

it('has a list for each token', () => {
  expect(names.filter((n) => ![...TEXT, ...GROUNDS, ...SHAPES, ...SERIES, ...OTHER].includes(n))).toEqual([])
  expect(names.length).toBeGreaterThan(10)
})

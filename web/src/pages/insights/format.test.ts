import { describe, expect, it } from 'vitest'
import { ciAnswer, delta, one, percent } from './format'

describe('delta', () => {
  it.each([
    ['a rise that is bad', delta(120, 100, { upIsBad: true }), '▲ 20% · was 100', 'fail'],
    ['a fall that is good', delta(80, 100, { upIsBad: true }), '▼ 20% · was 100', 'pass'],
    ['no side that is bad', delta(120, 100), '▲ 20% · was 100', undefined],
    ['nothing before', delta(3, 0, { upIsBad: true }), '▲ was 0', 'fail'],
    ['the same', delta(100, 100, { upIsBad: true }), '= same · was 100', undefined],
    [
      'points',
      delta(0.92, 0.89, { change: 'points', upIsBad: false, format: percent }),
      '▲ 3 pts · was 89%',
      'pass',
    ],
    ['plain', delta(5.1, 3.4, { change: 'plain', upIsBad: true, format: one }), '▲ was 3.4', 'fail'],
  ])('%s', (_, got, text, tone) => {
    expect([got.text, got.tone]).toEqual([text, tone])
  })
})

it.each([
  [88, 100, 7, 2, 'CI used 12% fewer minutes. 2 new findings.'],
  [150, 100, 7, 1, 'CI used 50% more minutes. 1 new finding.'],
  [100, 100, 7, 0, 'CI used the same minutes. No new findings.'],
  [4699, 0, 0, 0, 'CI used 4,699 minutes. No new findings.'],
])('the answer for %i minutes after %i', (now, was, days, found, text) => {
  expect(ciAnswer(now, was, days, found)).toBe(text)
})

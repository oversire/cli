import { expect, it } from 'vitest'
import { keyWidth } from './columns'

it.each([
  [[], 0],
  [['OV-1', 'SLING-12'], 8],
  [['SPELLBOOK-1234567'], 14],
])('gives the key column of %j %i letters', (keys, width) => {
  expect(keyWidth(keys)).toBe(width)
})

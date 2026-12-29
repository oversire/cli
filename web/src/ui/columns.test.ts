import { expect, it } from 'vitest'
import { keyPx, keyWidth } from './columns'

it.each([
  [[], 0],
  [['OV-1', 'SLING-12'], 8],
  [['SPELLBOOK-1234567'], 14],
])('gives the key column of %j %i letters', (keys, width) => {
  expect(keyWidth(keys)).toBe(width)
})

it.each([
  [[], 18],
  [['OV-1', 'OVERSIRE-1506'], 113],
  [['A'.repeat(44)], 337],
])('gives the key column of %j %i px', (keys, width) => {
  expect(keyPx(keys)).toBe(width)
})

import { expect, it } from 'vitest'
import { pageTitle } from './title'

it.each([
  ['DCE', 'Map', 'DCE: Map'],
  ['DCE', '', 'DCE'],
  ['DCE', undefined, 'DCE'],
  ['Failing runs', 'runs', 'Failing runs'],
])('pageTitle(%j, %j)', (title, view, want) => {
  expect(pageTitle(title, view)).toBe(want)
})

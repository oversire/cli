import { expect, it } from 'vitest'
import type { NeedsRow } from '../../api/wire/work'
import { marksOf } from './model'

it('marks a stuck item as urgent, and a question as one that needs the user', () => {
  const row = (kind: string, key: string) => ({ kind, key }) as NeedsRow
  const marks = marksOf([row('question', 'A-1'), row('stuck', 'A-2'), row('done', 'A-3')], [], undefined, {})
  expect([[...marks.needs], [...marks.urgent]]).toEqual([['A-1'], ['A-2']])
})

import { describe, expect, it } from 'vitest'
import type { GroomProposal, GroomReview } from '../../api/wire/groom'
import {
  applyCall,
  closed,
  failedText,
  headline,
  lineID,
  splitLines,
  sureLines,
  toEnhance,
  workTime,
} from './groomModel'

const line = (kind: string, keys: string[], more: Partial<GroomProposal> = {}): GroomProposal => ({
  confidence: 'sure',
  keys,
  kind,
  reason: 'r',
  ...more,
})

const merge = line('merge', ['A-1', 'A-2', 'A-3'], { keep: 'A-1' })
const done = line('done', ['A-4'], { confidence: 'maybe' })
const vague = line('vague', ['A-5', 'A-2'])

const review: GroomReview = {
  at: '2026-12-01T10:00:00Z',
  intake: {},
  keys: [],
  open: 9,
  result: {
    proposals: [
      merge,
      done,
      vague,
      line('merge', ['A-6', 'A-7']),
      line('fold', ['A-8']),
      line('relate', ['A-9'], { relation: { kind: 'other', key: 'A-1' } }),
      line('frob', ['A-10']),
    ],
  },
  rounds: 1,
  scope: 'all',
  skipped: [],
  worked: 90,
}

describe('the lines of a review', () => {
  it('drops a line that cannot be written', () => {
    const { changes, vague: kept } = splitLines(review)
    expect(changes.map(lineID)).toEqual(['merge:A-1,A-2,A-3', 'done:A-4'])
    expect(kept).toEqual([vague])
  })

  it('checks the sure lines and counts what they close', () => {
    expect([...sureLines([merge, done])]).toEqual(['merge:A-1,A-2,A-3'])
    expect(closed([merge, done])).toBe(3)
  })

  it.each([
    { name: 'the checked lines', enhance: false, begin: true, lines: [merge] },
    { name: 'with the vague lines for Enhance', enhance: true, begin: true, lines: [merge, vague] },
    { name: 'a try again', enhance: false, begin: false, lines: [merge] },
  ])('sends $name', ({ enhance, begin, lines }) => {
    expect(applyCall('ACME', { review, lines: [merge], enhance, begin })).toEqual({
      id: 'groom.apply',
      args: { project: 'ACME', lines, intake: {}, begin, review: review.at },
    })
  })

  it('gives no Enhance to a merged item', () => {
    expect(toEnhance(['A-5', 'A-2'], [merge])).toEqual(['A-5'])
  })

  it('gives the texts', () => {
    expect([headline(1), headline(3)]).toEqual(['1 change for your yes', '3 changes for your yes'])
    expect(failedText(done, 'No access.')).toBe('Close not written: No access.')
    expect(workTime(review, Date.parse(review.at) + 150_000)).toBe('4 min')
  })
})

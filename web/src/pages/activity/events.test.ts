import { describe, expect, it } from 'vitest'
import catalog from '../../../../contract/schema/event-kinds.json'
import type { Event } from '../../api/wire/event'
import { addNewest, days, domainOf, target } from './events'

const event = (seq: number, kind: string, o: Partial<Event> = {}): Event => ({
  seq,
  kind,
  id: `daemon:${seq}`,
  at: new Date(2026, 11, 24, 10, seq).toISOString(),
  seenAt: '',
  actor: 'flarco',
  actorType: 'human',
  summary: kind,
  via: 'daemon',
  ...o,
})

describe('the activity filter', () => {
  it('has a filter of the daemon for each kind of the catalog', () => {
    // A kind of a domain matches a pattern of that domain, so the daemon gives it for that chip.
    const lost = catalog.kinds.filter(
      ({ kind }) =>
        !domainOf(kind).kinds.some((p) => (p.endsWith('.*') ? kind.startsWith(p.slice(0, -1)) : kind === p)),
    )
    expect(lost).toEqual([])
  })

  it.each([
    ['item.created', 'items'],
    ['epic.closed', 'items'],
    ['artifact.comment.added', 'comments'],
    ['artifact.saved', 'oversire'],
    ['pr.merged', 'git'],
    ['verify.run.ended', 'ci'],
    ['approval.held', 'agents'],
    ['keepgoing.skipped', 'agents'],
    ['review.approved', 'reviews'],
    ['a.new.kind', 'oversire'],
  ])('puts %s in %s', (kind, domain) => {
    expect(domainOf(kind).id).toBe(domain)
  })

  it.each([
    ['ci.completed', { item: 'CAR-1', payload: { url: 'https://x/run' } }, { url: 'https://x/run' }],
    ['comment.created', { item: 'CAR-1', payload: { url: 'https://x/c' } }, { to: 'item/CAR-1' }],
    ['artifact.saved', { payload: { id: 'a b' } }, { to: 'artifacts?id=a%20b' }],
    ['pr.opened', { payload: { url: 'javascript:alert(1)' } }, {}],
  ])('opens %s', (kind, o, want) => {
    expect(target(event(1, kind, o))).toEqual(want)
  })
})

it('makes one line of the item rows of one item and one day', () => {
  const out = days([
    event(1, 'item.created', { item: 'CAR-1' }),
    event(2, 'item.updated', { item: 'CAR-1' }),
    event(3, 'item.updated', { item: 'CAR-2' }),
    event(4, 'comment.created', { item: 'CAR-1' }),
    event(5, 'item.updated', { item: 'CAR-1', at: new Date(2026, 11, 23, 9).toISOString() }),
  ])
  expect(out.map((d) => [d.day, d.lines.map((l) => `${l.event.seq}x${l.count}`)])).toEqual([
    ['2026-12-24', ['4x1', '3x1', '2x2']],
    ['2026-12-23', ['5x1']],
  ])
})

it.each([
  ['adds the new rows at the top', false, [5, 4], [5, 4, 3]],
  ['replaces the rows when there is a gap', true, [9, 8], [9, 8]],
])('%s', (_, more, page, want) => {
  const feed = { events: [event(4, 'a'), event(3, 'a')], more: false }
  const next = addNewest(feed, { events: page.map((n) => event(n, 'a')), more, head: 9, next: 0 })
  expect(next.events.map((e) => e.seq)).toEqual(want)
})

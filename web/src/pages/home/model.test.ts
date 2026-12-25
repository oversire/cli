import { expect, it } from 'vitest'
import type { Event } from '../../api/wire/event'
import { tracks, waiting } from './model'

const at = (minute: number) => Date.UTC(2026, 11, 24, 10, minute)

const rows = (list: [number, string, string?][]): Event[] =>
  list.map(([minute, kind, reason], seq) => ({
    seq,
    kind,
    id: `daemon:${seq}`,
    at: new Date(at(minute)).toISOString(),
    seenAt: '',
    actor: 'claude',
    actorType: 'agent',
    summary: '',
    via: 'daemon',
    session: 's1',
    ...(reason && { payload: { reason } }),
  }))

it.each([
  [
    'a turn with a question',
    rows([
      [1, 'session.started'],
      [2, 'turn.started'],
      [4, 'wait.started', 'question'],
      [5, 'wait.ended'],
      [7, 'turn.ended'],
    ]),
    ['1-2 other', '2-4 work', '4-5 wait', '5-7 work', '7-9 other'],
    'idle',
  ],
  [
    'a turn that started before the range',
    rows([
      [3, 'turn.ended'],
      [6, 'session.ended'],
    ]),
    ['0-3 work', '3-6 other'],
    'done',
  ],
  [
    'a permission that waits',
    rows([
      [2, 'turn.started'],
      [3, 'wait.started', 'permission'],
    ]),
    ['2-3 work', '3-9 wait'],
    'needs',
  ],
])('draws the lane of %s', (_, events, spans, state) => {
  const [track] = tracks(events, at(0), at(9))
  const minute = (t: number) => (t - at(0)) / 60_000
  expect(track?.spans.map((s) => `${minute(s.from)}-${minute(s.to)} ${s.kind}`)).toEqual(spans)
  expect(track?.state).toBe(state)
})

it.each([
  ['a held question', ['q1'], 1],
  ['a held question of an item with a second question', ['q2'], 2],
  ['no held question', [], 2],
])('counts what waits with %s', (_, held, want) => {
  const question = (id: string, key: string) => ({ id, key, answerable: true, askedAt: '', items: [] })
  const row = (page: string, key: string) => ({
    id: page,
    key,
    page,
    kind: 'question',
    acts: [],
    at: '',
    reason: '',
    title: '',
  })
  const needs = { rows: [row('needs/q1', 'CAR-1'), row('needs/q2', 'CAR-2')], waiting: 2, working: 0 }
  const questions = [question('q1', 'CAR-1'), question('q2', 'CAR-2'), question('q3', 'CAR-2')]
  expect(waiting(needs, questions, new Set(held))).toBe(want)
})

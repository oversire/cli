import { describe, expect, it } from 'vitest'
import type { Event } from '../../api/wire/event'
import { type Lane, lanes, place, rows, scale, ticks } from './timelineModel'

const EPIC = 'EPIC-1'
const at = (minutes: number) => new Date(Date.UTC(2026, 11, 25) + minutes * 60_000).toISOString()

type Extra = Partial<Pick<Event, 'item' | 'parentItem' | 'payload' | 'actorType' | 'summary'>>

let seq = 0
const ev = (kind: string, minutes: number, extra: Extra = {}): Event => ({
  actor: 'a',
  actorType: 'agent',
  at: at(minutes),
  id: `x:${++seq}`,
  item: 'OVERSIRE-1',
  kind,
  seenAt: at(minutes),
  seq,
  summary: kind,
  via: 'test',
  ...extra,
})

const run = (minutes: number, state = 'passed') => ev('verify.run.ended', minutes, { payload: { state } })
const human = (kind: string, extra: Extra) => ev(kind, 0, { actorType: 'human', ...extra })

describe('rows', () => {
  it.each([
    ['a prompt', human('prompt.submitted', { summary: 'Do it' }), 'you', 'You', 'You'],
    ['an answer', human('wait.ended', { payload: { cause: 'answer' } }), 'you', 'You', 'You'],
    ['a question', ev('wait.started', 0), 'agents', 'Asks you', 'Agent'],
    ['a comment of a person', human('comment.created', {}), 'agents', 'Comment', 'Agent'],
    ['a review', ev('review.ready', 0), 'agents', 'Ready', 'Agent'],
    ['an artifact', ev('artifact.published', 0), 'agents', 'File', 'Agent'],
    ['a file', ev('item.attachment_added', 0), 'agents', 'File', 'Agent'],
    ['a merge', ev('item.shipped', 0), 'git', 'Merged', 'Agent'],
    ['a push', human('git.push', {}), 'git', 'Pushed', 'git'],
    ['a CI pass', ev('ci.completed', 0, { payload: { conclusion: 'success' } }), 'ci', 'CI passed', 'CI'],
    ['a CI failure', ev('ci.completed', 0, { payload: { conclusion: 'failure' } }), 'ci', 'CI failed', 'CI'],
    ['a test run', run(0), 'ci', 'Tests', 'Agents'],
    ['a rerun', ev('ci.rerun', 0), 'system', 'System', 'OverSire'],
    ['an alert', ev('alert.sent', 0), 'system', 'System', 'OverSire'],
    ['an approval', ev('approval.allowed', 0), 'system', 'System', 'OverSire'],
    ['a stall', ev('verify.run.stalled', 0), 'system', 'System', 'OverSire'],
    ['an epic', ev('epic.created', 0), 'system', 'Epic', 'Agent'],
    ['a new item', ev('item.created', 0), 'system', 'New item', 'Agent'],
    ['an added item', ev('epic.item_added', 0), 'system', 'Added', 'Agent'],
    ['a removed item', ev('epic.item_removed', 0), 'system', 'Removed', 'Agent'],
  ])('%s', (_, event, who, word, actor) => {
    expect(rows([event], EPIC)).toMatchObject([{ who, word, actor }])
  })

  it.each([
    ['a prompt of the harness', human('prompt.submitted', { summary: '<task-notification>' })],
    ['a prompt of an agent', ev('prompt.submitted', 0, { summary: 'Do it' })],
    ['a wait that a prompt ends', human('wait.ended', { payload: { cause: 'prompt' } })],
    ['a canceled CI run', ev('ci.completed', 0, { payload: { conclusion: 'cancelled' } })],
    ['a state change', ev('item.state_changed', 0)],
  ])('gives no row for %s', (_, event) => {
    expect(rows([event], EPIC)).toEqual([])
  })

  it.each<[string, Event[], string[]]>([
    ['folds test runs', [run(0), run(30, 'failed'), run(80)], ['3 test runs, 1 failed']],
    ['splits after a pause', [run(0), run(120)], ['1 test run, all passed', '1 test run, all passed']],
    [
      'folds the added items of the epic',
      [ev('epic.item_added', 0), ev('epic.item_added', 1, { item: 'OVERSIRE-2' })],
      ['Added 2 items to the epic'],
    ],
    [
      'drops "Added" of an item that was made in the epic',
      [ev('item.created', 0, { summary: 'Title' }), ev('epic.item_added', 0)],
      ['Title'],
    ],
    [
      'drops the comment of a merge',
      [ev('item.shipped', 0, { summary: 'Shipped cli' }), ev('comment.created', 1, { summary: 'Merged.' })],
      ['Shipped cli'],
    ],
  ])('%s', (_, events, texts) => {
    expect(rows(events, EPIC).map((r) => r.text)).toEqual(texts)
  })
})

const started = (item: string, minutes: number, extra: Extra = {}) =>
  ev('item.state_changed', minutes, { item, payload: { group: 'started' }, ...extra })
const completed = (item: string, minutes: number) =>
  ev('item.state_changed', minutes, { item, payload: { group: 'completed' } })
const members = ['OVERSIRE-1', 'OVERSIRE-2', 'OVERSIRE-3'].map((key) => ({ key, title: key }))
const ms = (minutes: number) => Date.parse(at(minutes))

describe('lanes', () => {
  it('puts the items with no parent last, joins near spans and runs an open item to now', () => {
    const events = [
      started('OVERSIRE-3', 0),
      completed('OVERSIRE-3', 10),
      started('OVERSIRE-3', 14),
      completed('OVERSIRE-3', 20),
      started('OVERSIRE-1', 30, { parentItem: 'OVERSIRE-2' }),
    ]
    expect(lanes(events, members, EPIC, ms(60)).map((l) => [l.key, l.spans])).toEqual([
      ['OVERSIRE-2', [{ from: ms(30), to: ms(60) }]],
      [undefined, [{ from: ms(0), to: ms(20) }]],
    ])
  })
})

const work = (...spans: [number, number][]): Lane[] => [
  { title: '', spans: spans.map(([from, to]) => ({ from: ms(from), to: ms(to) })), marks: [] },
]

describe('scale', () => {
  it.each<[number, number]>([
    [39, 0],
    [41, 1],
  ])('cuts an empty time of %i minutes: %i gaps', (empty, gaps) => {
    const lane = work([0, 60], [60 + empty, 200])
    expect(scale(lane, true).gaps).toHaveLength(gaps)
    expect(scale(lane, false).gaps).toEqual([])
  })

  it('gives labels that are 50 px or more apart', () => {
    const axis = scale(work([0, 60], [600, 720], [4000, 4100]), true)
    const xs = ticks(axis, 600).map((t) => t.x * 600)
    expect(xs.length).toBeGreaterThan(1)
    for (const [i, x] of xs.slice(1).entries()) expect(x - (xs[i] ?? 0)).toBeGreaterThanOrEqual(50)
  })

  it('gives labels to a narrow chart of some days', () => {
    expect(ticks(scale(work([0, 5800]), false), 180).length).toBeGreaterThan(1)
  })

  it('makes one mark of two merges at one place', () => {
    const marks = [0, 1].map((n) => ({ at: ms(n), kind: 'merged' as const, item: `OVERSIRE-${n}` }))
    expect(place(marks, scale(work([0, 600]), false), 600)).toMatchObject([{ kind: 'merged', n: 2 }])
  })
})

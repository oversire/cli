import { describe, expect, it } from 'vitest'
import type { AgentSpan } from '../../api/wire/agent-span'
import type { Event } from '../../api/wire/event'
import type { ItemView } from '../../api/wire/work'
import {
  agentName,
  checkReport,
  compact,
  deletedText,
  duration,
  type Facing,
  lanes,
  mainButton,
  newerText,
  parentRule,
  planPart,
  refusedLine,
  runActs,
  sourceOf,
  stepActs,
  stepper,
  stepRows,
  timeParts,
  turnsOf,
  unsentAt,
  unsentNews,
  usageSince,
  waitingLine,
  waitingTitle,
} from './model'

const PLAN =
  '## Goal\n\nText\n\n## Technical plan\n\nDo it.\n\n```sh\n## not a heading\n```\n\n## Done when\n\nx'

const item = (patch: Partial<ItemView> = {}): ItemView => ({
  assignees: [],
  commentCount: 0,
  group: 'todo',
  key: 'CAR-1',
  labels: [],
  project: 'CAR',
  subItems: [],
  title: 'A door',
  updatedAt: '2026-12-01T00:00:00Z',
  url: 'https://tracker.test/CAR-1',
  ...patch,
})

const sub = (key: string, done: boolean) => ({ key, done, title: key })

describe('mainButton', () => {
  const none: Facing = { needs: [], sessions: [], planPending: false, sessionTab: false }
  const need = (kind: string, page: string) => ({
    acts: [],
    at: '',
    id: kind,
    key: 'CAR-1',
    kind,
    page,
    reason: '',
    title: '',
  })
  const session = { id: 'daemon:s1', state: 'working' } as Facing['sessions'][number]

  it.each([
    [
      'a question',
      {},
      { ...none, needs: [need('question', 'needs/q1')], sessions: [session] },
      'Answer',
      'needs/q1',
    ],
    ['a live session', {}, { ...none, sessions: [session] }, 'Open session', 'session/daemon%3As1'],
    [
      'the session tab',
      {},
      { ...none, sessions: [session], sessionTab: true },
      'Open session',
      'item/CAR-1/session',
    ],
    [
      'a review',
      {},
      { ...none, needs: [need('review', 'work/review/CAR-1')] },
      'Review',
      'work/review/CAR-1',
    ],
    ['a plan review', {}, { ...none, planPending: true }, 'Read the plan', 'item/CAR-1/plan'],
    ['a plan in the body', { body: PLAN }, none, 'Start', 'session.start'],
    ['no plan', { body: 'Text' }, none, 'Plan it', 'session.plan'],
    ['a done item', { group: 'done' }, none, undefined, undefined],
  ])('%s', (_, patch, facing, label, target) => {
    const got = mainButton(item(patch), facing)
    expect(got?.label).toBe(label)
    expect(got && ('to' in got ? got.to : got.action)).toBe(target)
  })
})

it('planPart gives the section "Technical plan"', () => {
  expect(planPart(PLAN)).toBe('Do it.\n\n```sh\n## not a heading\n```')
  expect(planPart('## Goal\n\nText')).toBe('')
})

it.each([
  ['no sub-item', item(), undefined],
  ['done with an open one', item({ group: 'done', subItems: [sub('CAR-2', false)] }), 'doneWithOpen'],
  ['all ended', item({ subItems: [sub('CAR-2', true)] }), 'canClose'],
  ['some open', item({ subItems: [sub('CAR-2', true), sub('CAR-3', false)] }), undefined],
  ['all done', item({ group: 'done', subItems: [sub('CAR-2', true)] }), undefined],
])('parentRule: %s', (_, view, want) => {
  expect(parentRule(view)).toBe(want)
})

it('stepper gives the place of a sub-item', () => {
  const siblings = [sub('CAR-2', true), sub('CAR-3', false), sub('CAR-4', false)]
  expect(stepper('CAR-3', siblings)).toEqual({ n: 2, of: 3, prev: 'CAR-2', next: 'CAR-4' })
  expect(stepper('CAR-9', siblings)).toBeUndefined()
})

it('checkReport sends the list with its ticks and a failure', () => {
  const steps = [{ text: 'Open the app' }, { text: 'Click Merge' }]
  expect(checkReport(steps, new Set([0]), 'The screen is black.')).toBe(
    'Manual check: 1 of 2 pass.\n- [x] Open the app\n- [ ] Click Merge\nFailure: The screen is black.',
  )
})

it('formats time and counts', () => {
  expect([duration(0), duration(4000), duration(125_000), duration(11_460_000)]).toEqual([
    '0 min',
    '4 s',
    '2 min',
    '3 h 11 min',
  ])
  expect([compact(12), compact(1250), compact(2_340_000)]).toEqual(['12', '1.3 k', '2.3 M'])
  expect(usageSince('2026-12-10T08:00:00Z', new Date('2026-12-24T00:00:00Z'))).toBe('2026-12-09')
})

it('timeParts takes tests and slot waits out of the agent time', () => {
  const parts = timeParts({
    total: { model: 100, machine: 60, remote: 10, tool: 5, you: 40 },
    machine: [
      { sub: 'test', ms: 30 },
      { sub: 'queue', ms: 20 },
      { sub: 'git', ms: 10 },
    ],
  })
  expect(parts.map((p) => [p.id, p.ms])).toEqual([
    ['agent', 125],
    ['you', 40],
    ['test', 30],
    ['slot', 20],
  ])
})

it('turnsOf joins the spans of a turn, the newest first', () => {
  const span = (turn: number, kind: string, start: number, end: number) =>
    ({
      session: 's1',
      turn,
      kind,
      start: new Date(start).toISOString(),
      end: new Date(end).toISOString(),
    }) as AgentSpan
  const got = turnsOf([
    span(1, 'model', 0, 10),
    span(1, 'you', 10, 30),
    span(2, 'tool', 40, 45),
    span(2, 'subagent', 45, 90),
  ])
  expect(got.map((t) => [t.turn, t.from, t.to, t.work, t.you])).toEqual([
    [2, 40, 90, 5, 0],
    [1, 0, 30, 10, 20],
  ])
})

it.each([
  ['comment.created', 'tracker'],
  ['item.state_changed', 'tracker'],
  ['pr.merged', 'github'],
  ['turn.ended', 'agents'],
  ['session.limited', 'oversire'],
  ['verify.run.ended', 'oversire'],
  ['review.approved', 'oversire'],
])('sourceOf %s is %s', (kind, want) => {
  expect(sourceOf(kind)).toBe(want)
})

it('lanes draws one line for each item: turns, waits and marks', () => {
  const at = (ms: number, kind: string, key = 'CAR-1') =>
    ({ at: new Date(ms).toISOString(), kind, item: key, session: 's1' }) as Event
  const got = lanes(
    'CAR-1',
    [
      at(0, 'turn.started'),
      at(100, 'wait.started'),
      at(150, 'wait.ended'),
      at(200, 'turn.ended'),
      at(300, 'git.commit'),
      at(400, 'turn.started', 'CAR-2'),
    ],
    1000,
  )
  expect([got.from, got.to]).toEqual([0, 1000])
  expect(got.rows).toEqual([
    {
      key: 'CAR-1',
      spans: [
        { from: 100, to: 150, kind: 'wait' },
        { from: 0, to: 200, kind: 'work' },
        { from: 300, to: 305, kind: 'other' },
      ],
    },
    { key: 'CAR-2', spans: [{ from: 400, to: 1000, kind: 'work' }] },
  ])
})

it.each([
  ['waits', false, ['skip']],
  ['working', false, ['done', 'skip']],
  ['asks', true, ['pass', 'gaps', 'skip']],
  ['failed', false, ['retry', 'skip']],
  ['done', false, []],
] as const)('stepActs of a %s step', (state, review, want) => {
  expect(stepActs(state, review)).toEqual(want)
})

it('lists a waiting step of the runbook with the steps that ran', () => {
  const runbook = {
    id: 'ship',
    name: 'Ship',
    steps: ['build', 'review'].map((id) => ({ id, name: id, agent: 'claude', prompt: id })),
  }
  const steps = [
    { step: 'review', round: 1, state: 'gaps' },
    { step: 'review', round: 2, state: 'working' },
  ] as const
  expect(stepRows({ runbook, steps: [...steps] })).toEqual([
    { step: 'build', round: 1, state: 'waits' },
    ...steps,
  ])
})

it.each([
  ['gate', ['approve', 'stop']],
  ['running', ['pause', 'stop']],
  ['paused', ['resume', 'stop']],
  ['done', []],
] as const)('runActs of a %s run', (state, want) => {
  expect(runActs(state)).toEqual(want)
})

it.each([
  ['claude b3641c90', 'Claude'],
  ['codex', 'Codex'],
  ['agent s1', 'an agent'],
])('agentName of %s', (agent, want) => {
  expect(agentName(agent)).toBe(want)
})

it.each([
  [{ at: '2026-12-25T08:00:00', by: 'flarco' }, 'Deleted today by flarco.'],
  [
    { at: '2026-12-23T08:00:00', by: 'flarco', agent: 'claude s1' },
    'Deleted on Dec 23 by flarco with Claude.',
  ],
  [{ at: '2026-12-23T08:00:00' }, 'Deleted on Dec 23.'],
])('deletedText of %o', (deleted, want) => {
  const text = deletedText({ ...deleted, until: '2027-01-24T08:00:00' }, new Date('2026-12-25T12:00:00'))
  expect(text).toBe(`${want} You can restore it until Jan 24, with its comments, files and relations.`)
})

it.each([
  [{ revision: 4, title: 'A', body: 'other' }, true],
  [{ revision: 4, title: 'B', body: 'text' }, true],
  [{ revision: 4, title: 'A', body: 'text' }, false], // only another field changed
  [{ revision: 3, title: 'A', body: 'text' }, false],
])('newerText of %o', (now, want) => {
  expect(newerText({ revision: 3, title: 'A', body: 'text' }, now)).toBe(want)
})

describe('unsent changes', () => {
  const refused = { id: 'r1', at: '', text: 'priority to High', reason: 'A time entry is open.' }
  const unsent = { tracker: 'Big Timer', count: 3, fields: ['status', 'assignees'] }

  it.each([
    ['status', 'Big Timer'],
    ['assignees', 'Big Timer'],
    ['priority', undefined],
  ] as const)('marks the field %s', (field, tracker) => {
    expect(unsentAt(unsent, field)).toBe(tracker)
    expect(unsentAt(undefined, field)).toBeUndefined()
  })

  it.each([
    [1, '1 change is not in Big Timer yet'],
    [3, '3 changes are not in Big Timer yet'],
  ])('counts %i', (count, title) => {
    expect(waitingTitle({ ...unsent, count })).toBe(title)
  })

  const now = new Date(2027, 0, 12, 14, 3)
  const at = (minutes: number, seconds = 0) => new Date(2027, 0, 12, 14, minutes, seconds).toISOString()
  const time = new Date(at(2)).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })

  it.each([
    ['a try in a minute', { since: at(2), nextTry: at(4) }, `Since ${time}. Next try in 1 min.`],
    ['a try in seconds', { since: at(2), nextTry: at(3, 20) }, `Since ${time}. Next try in 20 s.`],
    ['the time is over', { since: at(2), nextTry: at(3) }, `Since ${time}. It tries now.`],
    ['no next try', { since: at(2) }, `Since ${time}.`],
    ['no time', {}, ''],
  ])('tells the time: %s', (_, times, line) => {
    expect(waitingLine({ ...unsent, ...times }, now)).toBe(line)
  })

  it('gives the date of an older change', () => {
    const since = new Date(2027, 0, 10, 9, 0).toISOString()
    expect(waitingLine({ ...unsent, since }, now)).toContain('10')
  })

  it.each([
    [undefined, 'Change: priority to High.'],
    ['The priority is Medium again.', 'Change: priority to High. The priority is Medium again.'],
  ])('tells the refused change', (after, line) => {
    expect(refusedLine({ ...refused, ...(after ? { now: after } : {}) })).toBe(line)
  })

  it.each([
    ['a box comes', undefined, unsent, '3 changes are not in Big Timer yet'],
    ['the count changes', unsent, { ...unsent, count: 1 }, '1 change is not in Big Timer yet'],
    ['only the time changes', unsent, { ...unsent, nextTry: at(9) }, undefined],
    [
      'a refusal comes',
      unsent,
      { ...unsent, count: 0, refused: [refused] },
      'Big Timer refused a change: priority to High',
    ],
    ['the boxes go', unsent, undefined, 'No change waits for Big Timer'],
    ['there is no box', undefined, undefined, undefined],
  ])('tells the live region: %s', (_, was, is, news) => {
    expect(unsentNews(was, is)).toBe(news)
  })
})

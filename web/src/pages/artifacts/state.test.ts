import { describe, expect, it } from 'vitest'
import type { ArtifactCopy, ArtifactRow } from '../../api/wire/artifact'
import {
  ago,
  answer,
  copyMark,
  copyTarget,
  filtersOf,
  listRows,
  openRow,
  sessionMark,
  sortOf,
  sortParam,
  sortRows,
  viewer,
} from './state'

const AT = '2026-12-01T10:00:00Z'
const LATER = '2026-12-02T10:00:00Z'

const row = (id: string, more: Partial<ArtifactRow> = {}): ArtifactRow => ({
  comments: 0,
  id,
  latest: 1,
  local: `http://127.0.0.1:7690/artifacts/${id}`,
  machine: 'mbp',
  name: id,
  target: 'mac',
  tickets: [],
  updatedAt: AT,
  ...more,
})

const copy = (more: Partial<ArtifactCopy> = {}): ArtifactCopy => ({
  at: AT,
  state: 'published',
  target: 'mac',
  version: 2,
  ...more,
})

describe('copyMark', () => {
  it.each<[Partial<ArtifactRow>, string, string]>([
    [{}, 'queue', 'No version yet'],
    [{ copy: copy() }, 'pass', 'Published · v2'],
    [{ target: 'claude:work', copy: copy() }, 'pass', 'Published · v2 · shared with the org'],
    [{ copy: copy({ private: true }) }, 'you', 'Private · share in claude.ai · v2'],
    [{ copy: copy({ static: true }) }, 'pass', 'Static copy · v2 · the charts do not update on Claude'],
    [{ target: 'claude:work', copy: copy({ state: 'waiting' }) }, 'wait', 'Waiting for Claude · work · v2'],
    [{ copy: copy({ state: 'refused', reason: 'too large' }) }, 'stop', 'Not published · too large'],
    [{ copy: copy({ state: 'failed', unchecked: true }) }, 'fail', 'Failed · account not checked'],
  ])('%j', (more, state, text) => {
    expect(copyMark(row('a', more))).toEqual({ state, text })
  })
})

it('sessionMark names the session and the state', () => {
  const session = { id: 's1', harness: 'claude', title: 'Fix' }
  expect(sessionMark({ state: 'live', session })).toEqual({
    state: 'pass',
    text: 'Linked · claude · “Fix” · live',
  })
  expect(sessionMark({ state: 'broken' })).toEqual({ state: 'fail', text: 'Link broken' })
  expect(sessionMark({ state: 'none' }).text).toBe('Not linked')
})

describe('listRows', () => {
  const rows = [
    row('old', { kind: 'doc', tickets: ['ACME-1'], copy: copy() }),
    row('draft', { kind: 'canvas', project: 'WEB', draft: { at: LATER, files: 1, bytes: 1 } }),
    row('wait', { kind: 'doc', tickets: ['WEB-2'], copy: copy({ state: 'waiting' }) }),
    // A draft of the same put is not a changed draft.
    row('bad', {
      copy: copy({ state: 'failed' }),
      draft: { at: '2026-12-01T10:00:00.002Z', files: 1, bytes: 1 },
    }),
  ]
  it.each<[string, string[]]>([
    ['', ['draft', 'bad', 'old', 'wait']],
    ['kind=doc', ['old', 'wait']],
    ['state=draftChanged', ['draft']],
    ['state=noVersion', ['draft']],
    ['state=waiting', ['wait']],
    ['state=published', ['old']],
    ['state=notPublished', ['bad']],
    ['ticket=acme-1', ['old']],
    ['id=bad', ['bad']],
  ])('%s', (query, want) => {
    expect(listRows(rows, filtersOf({}, new URLSearchParams(query))).map((r) => r.id)).toEqual(want)
  })

  it('a project takes its own rows and the rows of its tickets', () => {
    const got = listRows(rows, filtersOf({ project: 'web' }, new URLSearchParams()))
    expect(got.map((r) => r.id)).toEqual(['draft', 'wait'])
  })

  it('answers with what needs a look first', () => {
    expect(answer(rows)).toBe('1 artifact waits for a target')
    expect(answer([rows[1], rows[3]] as ArtifactRow[])).toBe('1 artifact is not published')
    expect(answer([])).toBe('0 artifacts')
  })
})

it.each([
  ['http://127.0.0.1:7690/artifacts/t', 'mbp', { href: '/artifacts/t' }],
  [
    'http://mini.tail1.ts.net:7690/artifacts/t',
    'mini',
    { href: 'http://mini.tail1.ts.net:7690/artifacts/t' },
  ],
  ['http://127.0.0.1:7690/artifacts/t', 'mini', { off: 'Tailscale is off on mini.' }],
])('viewer of %s on %s', (link, machine, want) => {
  expect(viewer(link, machine, 'mbp')).toEqual(want)
})

it.each<[Partial<ArtifactCopy>, ReturnType<typeof copyTarget>]>([
  [{ target: 'claude:work', url: 'https://claude.ai/a/1' }, { href: 'https://claude.ai/a/1' }],
  [{ target: 'claude:work', url: 'javascript:alert(1)' }, undefined],
  [{ target: 'mac' }, { href: '/artifacts/a' }],
])('copyTarget of %j', (more, want) => {
  expect(copyTarget(row('a', { copy: copy(more) }), 'mbp')).toEqual(want)
})

it('ago counts minutes, hours and days', () => {
  const now = Date.parse(LATER)
  const times = [0, 5, 130, 3000].map((m) => ago(now - m * 60_000, now))
  expect(times).toEqual(['now', '5 min ago', '2 h ago', '2 d ago'])
})

const remote = { machine: 'mini', local: 'http://mini.tail1.ts.net:7690/artifacts/a' }

it.each<[string, Partial<ArtifactRow>, number | undefined, ReturnType<typeof openRow>]>([
  ['this machine', {}, undefined, { to: 'artifacts/view/a' }],
  ['a version', {}, 3, { to: 'artifacts/view/a?v=3' }],
  ['another machine', remote, undefined, { href: remote.local }],
  ['a version of another machine', remote, 3, { href: `${remote.local}/v/3` }],
  [
    'another machine with Tailscale off',
    { machine: 'mini' },
    undefined,
    { off: 'Tailscale is off on mini.' },
  ],
])('openRow: %s', (_, more, version, want) => {
  expect(openRow(row('a', more), 'mbp', version)).toEqual(want)
})

describe('sortRows', () => {
  // Each column: "a" is before "b" in an ascending sort.
  const a = row('a', {
    title: 'Alpha',
    kind: 'canvas',
    tickets: ['WEB-2'],
    machine: 'mba',
    copy: copy({ version: 2 }),
    session: { state: 'broken' },
  })
  const b = row('b', {
    title: 'beta',
    kind: 'doc',
    tickets: ['WEB-10'],
    machine: 'mbp',
    updatedAt: LATER,
    copy: copy({ version: 10 }),
    session: { state: 'live' },
  })
  const none = row('none', {
    title: 'zeta',
    kind: 'report',
    machine: 'top',
    updatedAt: '2026-11-01T10:00:00Z',
  })
  const ids = (param: string | null) => sortRows([b, none, a], sortOf(param)).map((r) => r.id)

  it.each<[string, string[], string[]]>([
    ['name', ['a', 'b', 'none'], ['none', 'b', 'a']],
    ['type', ['a', 'b', 'none'], ['none', 'b', 'a']],
    ['ticket', ['a', 'b', 'none'], ['b', 'a', 'none']],
    ['machine', ['a', 'b', 'none'], ['none', 'b', 'a']],
    ['changed', ['none', 'a', 'b'], ['b', 'a', 'none']],
    ['published', ['none', 'a', 'b'], ['b', 'a', 'none']],
    ['session', ['a', 'b', 'none'], ['b', 'a', 'none']],
  ])('by %s in both directions', (by, up, down) => {
    expect(ids(by)).toEqual(up)
    expect(ids(`-${by}`)).toEqual(down)
  })

  it('shows the newest change first by default', () => {
    expect(ids(null)).toEqual(['b', 'a', 'none'])
    expect(ids('nothing')).toEqual(['b', 'a', 'none'])
    expect(sortParam(sortOf(null))).toBeUndefined()
    expect(sortParam(sortOf('-name'))).toBe('-name')
  })
})

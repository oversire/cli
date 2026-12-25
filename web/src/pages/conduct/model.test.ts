import { describe, expect, it } from 'vitest'
import type { ConductRun, ConductWorker } from '../../api/wire/conduct'
import {
  gateLines,
  needs,
  newForm,
  runAnswer,
  runTitle,
  startArgs,
  ticketState,
  tokenLine,
  upNext,
  workerStrip,
} from './model'

const T = Date.parse('2026-12-21T10:00:00Z')
const at = (min: number) => new Date(T + min * 60_000).toISOString()

const ticket = (key: string, state: ConductWorker['state'], more: Partial<ConductWorker> = {}) => ({
  key,
  title: `Ticket ${key}`,
  blockers: [],
  external: [],
  repos: ['cli'],
  kind: 'subagent' as const,
  state,
  ...more,
})

const run = (tickets: ConductWorker[], more: Partial<ConductRun> = {}): ConductRun => ({
  id: 'r-4a44bd',
  scope: { kind: 'epic', project: 'OVERSIRE', shortId: '4a44bd', item: 'EPIC-1', title: 'Map' },
  machine: 'mbp',
  root: '/ws',
  repos: ['cli'],
  branch: 'epic-4a44bd',
  worktree: '/ws/.wt/epic-4a44bd',
  base: {},
  files: '/data',
  slots: 2,
  workers: 'subagent',
  gates: { merge: 'touched', finish: 'merge', extra: [] },
  conductor: {},
  state: 'running',
  tickets,
  log: [],
  started: at(0),
  updated: at(0),
  ...more,
})

const tests = [{ cmd: 'go test ./conduct', passed: 4, failed: 1 }]
const mixed = run(
  [
    ticket('A-1', 'merged', {
      started: at(1),
      reported: at(5),
      merged: at(6),
      tokens: { input: 600, output: 400, cacheRead: 9, cacheWrite1h: 0, cacheWrite5m: 0, reasoning: 0 },
      report: { verdict: 'done', commits: {}, tests, differs: [], shots: 0, open: [] },
    }),
    ticket('A-2', 'working', { started: at(2), note: 'runs the tests' }),
    ticket('A-3', 'blocked', { started: at(7), note: 'no login' }),
    ticket('A-4', 'open', { blockers: ['A-1'] }),
    ticket('A-5', 'open', { blockers: ['A-2'], external: ['X-9'] }),
  ],
  { tokens: { input: 3000, output: 1000, cacheRead: 9, cacheWrite1h: 0, cacheWrite5m: 0, reasoning: 0 } },
)

describe('the run page', () => {
  it('says the step of each ticket, the title and what needs the user', () => {
    expect(mixed.tickets.map((t) => ticketState(mixed, t).word)).toEqual([
      'Merged',
      'In work · tests',
      'Blocked',
      'Ready',
      'Waits A-2, X-9',
    ])
    expect(runTitle(mixed)).toBe('1 of 5 tickets merged')
    expect(runAnswer(mixed)).toContain('1 worker writes code, 0 tickets in the merge gate. No forecast')
    expect(needs(mixed)).toEqual([{ key: 'A-3', text: 'no login' }])
  })

  it('puts each worker in the first free lane, and each merge in the merge lane', () => {
    const { lanes, blocks } = workerStrip(mixed)
    expect(lanes.map((l) => l.label)).toEqual(['Worker 1', 'Worker 2', 'Merged'])
    expect(blocks.map((b) => [b.id, b.lane, b.end === undefined])).toEqual([
      ['A-1', 'w0', false],
      ['A-2', 'w1', true],
      ['A-3', 'w0', false],
      ['merged:A-1', 'merged', false],
    ])
  })

  it.each([
    ['running', 2, undefined, 'starts at the next step of the conductor'],
    ['paused', 2, undefined, 'the run is paused'],
    ['running', 1, undefined, 'waits for a slot'],
    ['running', 2, 1, 'the pace holds the new starts'],
  ] as const)('%s with %d slots: the next ticket %s', (state, slots, allowed, why) => {
    const forecast =
      allowed === undefined ? undefined : { allowed, done: at(60), medianSec: 60, remaining: 4, text: '' }
    const next = upNext({ ...mixed, state, slots, ...(forecast ? { forecast } : {}) })
    expect(next).toEqual({ ready: [{ key: 'A-4', title: 'Ticket A-4', why }], waits: 1 })
  })

  it('shows the gates and the tokens', () => {
    expect(gateLines(mixed)).toEqual([
      'Worker · localized tests · 4 passed, 1 failed',
      'Merge · gate 2 after merges that touch merged files',
      'Finish · gate 3: impacted tests of all suites, then a merge to main · waits for 4 of 5 tickets',
    ])
    expect(tokenLine(mixed)).toBe('3k in + 1k out, no cache reads · conductor 75 % · workers 25 %')
  })
})

describe('the start of a run', () => {
  const form = newForm(new URLSearchParams())

  it.each([
    ['oversire-12', { key: 'OVERSIRE-12' }],
    ['OVERSIRE/4a44bd', { project: 'OVERSIRE', epic: '4a44bd' }],
    ['4a44bd', { epic: '4a44bd' }],
  ])('reads the scope %s', (scope, want) => {
    expect(startArgs({ ...form, scope })).toMatchObject(want)
  })

  it('has no args without a scope', () => {
    expect(startArgs(form)).toBeUndefined()
  })

  it('takes the values of the URL and sends the choices of the form', () => {
    const from = newForm(new URLSearchParams('epic=OVERSIRE/4a44bd'))
    const args = startArgs({
      ...from,
      harness: 'opencode',
      model: ' glm-5.4 ',
      machine: 'mini',
      agent: 'codex-general',
      workerMachines: ['mini', 'mbp'],
      repos: 'cli, cloud',
      checks: 'cli:go test ./...\n\n',
    })
    // Subagents have no agent and no other machine.
    expect(args).toMatchObject({
      conductor: 'opencode:glm-5.4',
      agent: '',
      workerMachines: [],
      repos: ['cli', 'cloud'],
      finishCheck: ['cli:go test ./...'],
    })
    const session = startArgs({
      ...from,
      machine: 'mini',
      workers: 'session',
      agent: 'codex-general',
      workerMachines: ['mini', 'mbp'],
    })
    expect(session).toMatchObject({ agent: 'codex-general', workerMachines: ['mbp'] })
  })
})

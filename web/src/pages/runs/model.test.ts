import { describe, expect, it } from 'vitest'
import type { CIRunView } from '../../api/wire/ci'
import type { VerifyRun } from '../../api/wire/verify-run'
import type { VerifyStats } from '../../api/wire/verify-stats'
import { ciFix, hasSession, verifyFix } from './fix'
import { type Filter, filterRuns, joinRuns, liveAnswer, liveTitle, orgs, pickRun, tabOf } from './model'
import { copyCommand, units, verifyAnswer, verifyTitle } from './verifyText'

const T = Date.parse('2026-12-01T10:00:00Z')
const at = (s: number) => new Date(T + s * 1000).toISOString()

const ci = (id: string, s: number, more: Partial<CIRunView> = {}): CIRunView => ({
  attempt: 1,
  branch: 'main',
  conclusion: 'success',
  event: 'push',
  id,
  name: 'ci',
  repo: 'oversire/cli',
  sha: 'a',
  startedAt: at(s),
  status: 'completed',
  updatedAt: at(s + 1),
  url: '',
  ...more,
})

const run = (id: string, s: number, more: Partial<VerifyRun> = {}): VerifyRun => ({
  command: 'go test ./...',
  dir: '/src/cli',
  full: false,
  id,
  key: 'k',
  machine: 'mini',
  queuedAt: at(s),
  repo: 'oversire/cli',
  requester: 'mbp',
  startedAt: at(s),
  state: 'passed',
  tool: 'go test',
  ...more,
})

const items = joinRuns(
  [
    ci('old', 1, { conclusion: 'failure' }),
    ci('new', 5),
    ci('lint', 3, { name: 'lint', conclusion: 'failure', item: 'OVERSIRE-1' }),
    ci('known', 2, { name: 'e2e', conclusion: 'failure', ignored: true, repo: 'flarco/x' }),
  ],
  [run('v1', 4, { state: 'timedOut' }), run('v2', 6, { command: 'npm test', state: 'running' })],
)

describe('the lists', () => {
  it.each<[Partial<Filter>, string[]]>([
    [{}, ['v2', 'new', 'v1', 'lint', 'known', 'old']],
    [{ tab: 'failed' }, ['v1', 'lint', 'old']],
    [{ tab: 'failed', latest: true }, ['v1', 'lint']],
    [{ chips: ['verify'] }, ['v2', 'v1']],
    [{ chips: ['github', 'flarco'] }, ['known']],
    [{ tab: 'linked' }, ['lint']],
    [{ tab: 'unlinked', latest: true }, ['v2', 'new', 'v1', 'known']],
  ])('shows the runs of %j', (filter, want) => {
    const got = filterRuns(items, { tab: 'all', chips: [], latest: false, ...filter })
    expect(got.map((r) => r.ci?.id ?? r.verify?.id)).toEqual(want)
  })

  it('gives the orgs and the page of each run', () => {
    expect(orgs(items)).toEqual(['flarco', 'oversire'])
    expect(items.map((i) => i.to).slice(0, 2)).toEqual(['run/verify/v2', 'run/oversire/cli/new'])
  })

  it.each<[string | undefined, string]>([
    [undefined, 'live'],
    ['failed', 'failed'],
    ['other', 'live'],
  ])('gives the tab of the filter %s', (filter, want) => {
    expect(tabOf(filter)).toBe(want)
  })
})

describe('the live page', () => {
  const stats = { requests: 8995, cached: 258, waits: { medianSeconds: 1 } } as VerifyStats
  const stall = { hint: 'Look at the screen.', since: at(0) }

  it.each<[VerifyRun[], string, string]>([
    [
      [],
      'No runs now',
      'This week, a run waited 0:01 for a slot, and a saved result answered 258 of 8,995 requests.',
    ],
    [
      [run('a', 0, { state: 'running', stall }), run('b', 1, { state: 'queued' })],
      '1 run now, 1 waits',
      'go test ./... in cli gives no output for 6:12.',
    ],
  ])('has the title and the answer for %j', (runs, title, answer) => {
    const list = joinRuns([], runs)
    expect(liveTitle(list)).toBe(title)
    expect(liveAnswer(list, stats, T + 372_000)).toBe(answer)
  })

  it('shows a run with a problem, else the oldest that runs, else the newest', () => {
    const old = run('old', 1, { state: 'running' })
    const bad = run('bad', 2, { state: 'running', failedTests: ['TestA'] })
    expect(pickRun([run('done', 3), bad, old])?.id).toBe('bad')
    expect(pickRun([run('done', 3), old])?.id).toBe('old')
    expect(pickRun([run('done', 3), run('before', 0)])?.id).toBe('done')
  })
})

describe('the words of a Verify run', () => {
  const map = (n: number) => ({
    mode: 'some' as const,
    units: Array.from({ length: n }, (_, i) => ({ key: `${i}`, name: `${i}`, state: 'run' as const })),
  })
  const passed = (names: string[]) => names.map((name) => ({ name, state: 'passed' as const }))
  const running = { state: 'running' as const }

  it.each<[Partial<VerifyRun>, string]>([
    [{ ...running, selection: map(60), spans: passed(['a', 'b']) }, '2 of 60 packages done'],
    [{ ...running, spans: passed(['src/a.test.ts']), command: 'npm test', tool: 'npm test' }, '1 file done'],
    [{ ...running }, 'The run goes on'],
    [{ ...running, selection: map(3), spans: [{ name: 'a', state: 'failed' }] }, '1 package failed, 2 to go'],
    [{ spans: passed(['a', 'b', 'c']) }, 'All 3 packages passed'],
    [{ state: 'failed', failedTests: ['TestA'] }, '1 test failed'],
    [{ state: 'queued' }, 'This run waits for a slot on mini'],
    [{ ...running, stall: { hint: '', since: at(0) } }, 'No output for 6:12'],
    [{ state: 'cancelled', reason: 'A user cancelled the run.' }, 'A user cancelled the run'],
    [{ state: 'timedOut' }, 'The run timed out'],
  ])('has the title for %j', (more, want) => {
    const r = run('a', 0, more)
    expect(verifyTitle(r, units(r, r.spans ?? []), T + 372_000)).toBe(want)
  })

  it.each<[Partial<VerifyRun>, string]>([
    [{ ...running, usualMs: 40_000 }, '0:17, usually 0:40.'],
    [{ durationMs: 37_000, usualMs: 40_000 }, 'It took 0:37, 0:03 less than usual.'],
    [{ durationMs: 37_000 }, 'It took 0:37.'],
  ])('has the answer for %j', (more, want) => {
    expect(verifyAnswer(run('a', 0, more), T + 17_000)).toBe(`go test ./... in cli on mini. ${want}`)
  })

  it('gives the command to run it again', () => {
    expect(copyCommand(run('a', 0, { fromDir: "/src/it's here", full: true }))).toBe(
      "cd '/src/it'\\''s here' && oversire verify --fresh --full -- go test ./...",
    )
  })
})

describe('the text for an agent', () => {
  it('names the run, at most 10 failed tests and the command that reads the log', () => {
    const failedTests = Array.from({ length: 12 }, (_, i) => `Test${i}`)
    const fix = verifyFix(run('vr_1', 0, { state: 'failed', failedTests, item: 'OVERSIRE-1' }))
    expect(fix.item).toBe('OVERSIRE-1')
    expect(fix.text).toContain('go test ./... in cli on mini (Verify vr_1)')
    expect(fix.text).toContain('- Test9\nand 2 more.')
    expect(fix.text).not.toContain('Test10')
    expect(fix.text).toContain('Read the log: oversire verify show vr_1 --log')
  })

  it('names the failed step of a CI run', () => {
    const fix = ciFix(ci('7', 0), [{ job: 'test', jobId: '9', step: 'go test', messages: ['secret line'] }])
    expect(fix.text).toContain('- test / go test')
    expect(fix.text).toContain('oversire ci logs 9 --repo oversire/cli')
    expect(fix.text).not.toContain('secret line')
  })

  it.each<[string, string | undefined, boolean]>([
    ['working', 'OVERSIRE-1', true],
    ['needsInput', 'OVERSIRE-1', true],
    ['done', 'OVERSIRE-1', false],
    ['working', 'OVERSIRE-2', false],
    ['working', undefined, false],
  ])('sends to a %s session of %s: %s', (state, item, want) => {
    expect(hasSession([{ key: 'OVERSIRE-1', state }], item)).toBe(want)
  })
})

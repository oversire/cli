import { describe, expect, it } from 'vitest'
import type { CIRunView, PullRow } from '../../api/wire/ci'
import { checkState } from './model'

const pull: PullRow = {
  author: 'flarco',
  base: 'main',
  draft: false,
  head: 'feature',
  headSha: 'aaa',
  mine: true,
  number: 7,
  repo: 'oversire/cli',
  state: 'OPEN',
  title: 'A change',
  updatedAt: '2026-12-01T10:00:00Z',
  url: '',
}

const run = (id: string, more: Partial<CIRunView> = {}): CIRunView => ({
  attempt: 1,
  branch: 'feature',
  conclusion: 'success',
  event: 'push',
  id,
  name: id,
  repo: 'oversire/cli',
  sha: 'aaa',
  status: 'completed',
  updatedAt: '2026-12-01T10:00:00Z',
  url: '',
  workflow: id,
  ...more,
})

const failed = { conclusion: 'failure' }
const running = { conclusion: '', status: 'in_progress' }

describe('the check state of a pull request', () => {
  it.each<[string, Partial<PullRow>, CIRunView[], string | undefined, string | undefined]>([
    ['no run', {}, [], undefined, undefined],
    ['all passed', {}, [run('ci'), run('lint')], 'pass', undefined],
    [
      'a skipped one does not count',
      {},
      [run('ci', { conclusion: 'skipped' }), run('lint')],
      'pass',
      undefined,
    ],
    ['one runs', {}, [run('ci'), run('lint', running)], 'run', undefined],
    ['the worst counts', {}, [run('ci', running), run('lint', failed)], 'fail', 'lint'],
    [
      'one waits for approval',
      {},
      [run('ci'), run('cd', { conclusion: '', status: 'waiting' })],
      'you',
      undefined,
    ],
    [
      'the latest run of a workflow',
      {},
      [run('new'), run('old', { ...failed, workflow: 'new' })],
      'pass',
      undefined,
    ],
    [
      'a different head or repo',
      {},
      [run('ci', { ...failed, sha: 'b' }), run('x', { ...failed, repo: 'o/r' })],
      undefined,
      undefined,
    ],
    ['no head commit: the branch', { headSha: '' }, [run('ci', { ...failed, sha: 'b' })], 'fail', 'ci'],
  ])('%s', (_, more, runs, state, bad) => {
    const checks = checkState({ ...pull, ...more }, runs)
    expect([checks.state, checks.failed?.id]).toEqual([state, bad])
  })
})

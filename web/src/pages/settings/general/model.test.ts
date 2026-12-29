import { describe, expect, it } from 'vitest'
import type { AlertHistoryRow } from '../../../api/wire/alerts'
import type { VendorKind } from '../../../api/wire/app-call'
import {
  addable,
  alertResult,
  type BackupStatus,
  backupFault,
  inSource,
  keyed,
  type LogSource,
  lastCopy,
  lineText,
  logQuery,
  ownerGroups,
  type Pick,
  pickOf,
  pickValues,
  saveAccount,
} from './model'

describe('the three events of Alerts', () => {
  const notices = { sessionDone: true, items: { agentDone: true }, sound: { ready: false } }

  it.each<[Pick, Record<string, boolean>]>([
    ['sound', { sessionDone: true, 'items.agentDone': true, 'sound.ready': true }],
    ['notice', { sessionDone: true, 'items.agentDone': true, 'sound.ready': false }],
    ['off', { sessionDone: false, 'items.agentDone': false }],
  ])('%s writes its keys', (pick, values) => {
    expect(pickValues('ready', pick)).toEqual(values)
  })

  it('is off when one of its switches is off', () => {
    expect(pickOf(notices, 'ready')).toBe('notice')
    expect(pickOf({ ...notices, sessionDone: false }, 'ready')).toBe('off')
  })
})

describe('the account form', () => {
  const kind: VendorKind = {
    provider: 'plane',
    name: 'Plane',
    layer: 'tracker',
    auth: [],
    fields: [
      { key: 'url', label: 'Address', kind: 'url' },
      { key: 'workspace', label: 'Workspace', kind: 'text' },
      { key: 'token', label: 'Token', kind: 'secret' },
    ],
  }

  it.each([
    ['a new account', 'fake-token', undefined, { token: 'fake-token' }],
    ['a change with no new token', '', 'plane:a', { replacing: 'plane:a' }],
  ])('sends %s with an empty secret field', async (_, secret, replacing, extra) => {
    const inputs = { url: { value: '' }, workspace: { value: ' a ' }, token: { value: secret } }
    let left: string | undefined
    let sent: object | undefined
    await saveAccount(kind, inputs, replacing, async (args) => {
      left = inputs.token.value
      sent = args
    })
    expect(left).toBe('')
    expect(sent).toEqual({ provider: 'plane', values: { workspace: 'a' }, ...extra })
  })
})

describe('the repository list', () => {
  const owners = [
    {
      id: 'acme',
      repos: [
        { repo: 'acme/api', tracked: true },
        { repo: 'acme/web', tracked: false },
      ],
    },
    { id: 'me', error: 'no access' },
  ]
  const hooks = [{ target: 'Acme/API', vendor: 'github', state: 'error' }]

  it.each([
    ['all', '', ['acme/api', 'acme/web'], ['acme', 'me']],
    ['tracked', '', ['acme/api'], ['acme', 'me']],
    ['problems', '', ['acme/api'], ['acme', 'me']],
    ['all', 'WEB', ['acme/web'], ['acme']],
    ['all', 'web acme', ['acme/web'], ['acme']],
  ] as const)('filter %s with "%s"', (filter, text, repos, logins) => {
    const groups = ownerGroups(owners, hooks, ['Acme'], filter, text)
    expect(groups.map((g) => g.login)).toEqual(logins)
    expect(groups.flatMap((g) => g.repos.map((r) => r.repo))).toEqual(repos)
    expect(groups[0]).toMatchObject({ all: true, tracked: 1, total: 2 })
  })

  it.each([
    ['other/lib', 'other/lib'],
    ['ACME/web', undefined],
    ['other/old', undefined],
    ['lib', undefined],
  ])('offers to add %s', (text, want) => {
    expect(addable(owners, ['other/old'], text)).toBe(want)
  })
})

it.each<[LogSource, string | undefined, string[]]>([
  ['all', undefined, ['poll', 'web rows is undefined', 'web PUT /v1/items/{key} 500']],
  ['daemon', undefined, ['poll']],
  ['web', 'web', ['poll', 'web rows is undefined', 'web PUT /v1/items/{key} 500']], // the daemon filters
])('shows the lines of the source %s, with the failure of a web page', (source, asked, want) => {
  const line = { at: '2026-01-01T00:00:00Z', level: 'error' as const }
  const lines = [
    { ...line, message: 'poll', attrs: { err: 'not shown' } },
    { ...line, message: 'web', attrs: { source: 'web', err: 'rows is undefined' } },
    {
      ...line,
      message: 'web',
      attrs: { source: 'web', err: 'Internal', call: 'PUT /v1/items/{key}', status: '500' },
    },
  ]
  expect(logQuery('all', source, '', 200).source).toBe(asked)
  expect(inSource(lines, source).map(lineText)).toEqual(want)
})

it('reads the log with no empty filter, and keys equal lines apart', () => {
  expect(logQuery('all', 'all', '', 200)).toEqual({ level: undefined, q: undefined, limit: 200 })
  const line = { at: '2026-01-01T00:00:00Z', level: 'info' as const, message: 'poll' }
  const [a, b] = keyed([line, line])
  expect(a?.key).not.toBe(b?.key)
  // A new line does not move the key of an old line.
  expect(keyed([{ ...line, message: 'start' }, line])[1]?.key).toBe(a?.key)
})

describe('the result of a cloud alert', () => {
  const row = {
    startedAt: '2026-01-01T00:00:00Z',
    request: 'question',
    state: 'skipped',
    reason: 'answered',
    waitedSec: 180,
  } as AlertHistoryRow

  it.each<[Partial<AlertHistoryRow>, string]>([
    [{}, 'Not sent: answered after 3 min'],
    [{ state: 'waiting' }, 'Waits for 5 min'],
    [{ state: 'sent', sentAt: '2026-01-01T00:10:00Z' }, 'Sent after 10 min'],
    [
      { reason: 'failed', attempts: [{ at: '', channel: 'c1', status: 404 }] },
      'Not sent: discord answered 404',
    ],
  ])('%o', (change, want) => {
    const now = Date.parse('2026-01-01T00:05:00Z')
    expect(alertResult({ ...row, ...change }, now, { c1: 'discord' })).toBe(want)
  })
})

describe('the backup', () => {
  const status: BackupStatus = { folder: '/Volumes/B', items: 2914, files: 1 }
  const now = new Date('2026-12-25T12:00:00')

  it.each<[Partial<BackupStatus>, string]>([
    [{}, 'No copy yet.'],
    [
      { lastGood: '2026-12-25T03:04:00' },
      'Today, 3:04 AM, with 2,914 tickets and 1 file. Each file of the copy opened.',
    ],
    [
      { lastGood: '2026-12-23T15:04:00', lost: 2 },
      'Dec 23, 3:04 PM, with 2,914 tickets and 1 file. Files with no bytes: 2.',
    ],
  ])('the last copy %o', (change, want) => {
    expect(lastCopy({ ...status, ...change }, now)).toBe(want)
  })

  it.each([
    [
      'backup: the folder is not there: /Volumes/B',
      'The folder /Volumes/B is not there. Connect the disk, then select "Back up now".',
    ],
    ['backup: the disk is full', 'The disk is full. Select "Back up now" to try again.'],
  ])('the fault %s', (fault, want) => {
    expect(backupFault({ ...status, fault })).toBe(want)
  })
})

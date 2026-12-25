import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { loadSession } from '../../../api/session'
import type { AgentSecretKey } from '../../../api/wire/daemon'
import type { AgentAccountDef, AgentDef, RateCard, RateRow } from '../../../api/wire/store'
import { failure, saveWhole } from './api'
import {
  accountBody,
  accountDraft,
  agentBody,
  agentDraft,
  copyDay,
  droppedSecrets,
  paceChoice,
  pricingBody,
  pricingDraft,
  rowsOn,
  secretKeys,
  withoutRow,
  withPaceChoice,
  withRow,
} from './model'

beforeAll(async () => {
  vi.stubGlobal('fetch', async () => Response.json({ home: 'mbp', access: 'full' }))
  await loadSession()
})
afterEach(() => vi.unstubAllGlobals())

// A daemon that holds one record. It gives the calls that changed something.
function daemon(record: unknown, refuse?: { status: number; body: unknown }) {
  const writes: unknown[] = []
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    if (init.method === 'GET') {
      return record ? Response.json({ def: record }) : Response.json({ error: 'No agent.' }, { status: 404 })
    }
    writes.push([init.method, url, JSON.parse(String(init.body))])
    return Response.json(refuse?.body ?? {}, { status: refuse?.status ?? 200 })
  })
  return writes
}

describe('a save of a whole record', () => {
  const opened = { name: 'a', model: 'opus' }
  const changed = 'Changed on mbp. Look again.'
  const taken = 'The name a is in use.'
  it.each([
    ['unchanged', opened, opened, undefined, 1],
    ['new', undefined, undefined, undefined, 1],
    ['changed after the form opened', opened, { name: 'a', model: 'haiku' }, changed, 0],
    ['removed after the form opened', opened, undefined, changed, 0],
    ['new with a name in use', undefined, opened, taken, 0],
  ])('%s', async (_, open, now, text, count) => {
    const writes = daemon(now)
    const save = saveWhole({
      path: '/v1/agents/a',
      opened: open,
      pick: (v) => (v as { def: typeof opened }).def,
      body: { name: 'a' },
      taken,
    })
    expect(await save.then(() => undefined, failure)).toBe(text)
    expect(writes).toHaveLength(count)
  })

  it('tells that the revision is old', async () => {
    daemon(undefined, { status: 409, body: { error: 'stale', current: { revision: 3 } } })
    const save = saveWhole({ path: '/v1/x', opened: undefined, pick: (v) => v, body: {}, taken })
    expect(await save.then(() => undefined, failure)).toBe(changed)
  })
})

describe('an agent', () => {
  const def: AgentDef = {
    name: 'review',
    cli: 'claude',
    model: 'opus',
    flags: ['--verbose'],
    env: [
      { key: 'REGION', value: 'eu', secret: false },
      { key: 'TOKEN', secret: true },
    ],
    updatedAt: '2026-12-25T10:00:00Z' as unknown as AgentDef['updatedAt'],
    updatedBy: 'mbp',
  }

  it('sends what the daemon gave, with no empty field', () => {
    const { updatedBy: _, ...sent } = def
    expect(agentBody(agentDraft(def), def)).toEqual(sent)
    expect(agentBody({ ...agentDraft(), name: ' new ', cli: '' })).toEqual({ name: 'new', env: [] })
  })

  it('deletes the secrets that lost their row', () => {
    const body = agentBody({ ...agentDraft(def), env: [] }, def)
    const stored = [{ scope: 'shared', agent: 'review', key: 'TOKEN' }] as AgentSecretKey[]
    expect(droppedSecrets(secretKeys(def), secretKeys(body), stored)).toEqual(stored)
    expect(droppedSecrets(secretKeys(def), secretKeys(def), stored)).toEqual([])
  })
})

describe('an account', () => {
  it.each([
    ['claude', 'anthropic', 'subscription', undefined],
    ['claude', 'anthropic', 'oauth', 'CLAUDE_CODE_OAUTH_TOKEN'],
    ['claude', 'anthropic', 'api_key', 'ANTHROPIC_API_KEY'],
    ['claude', 'zai', 'api_key', 'ANTHROPIC_AUTH_TOKEN'],
    ['codex', 'openai', 'api_key', 'OPENAI_API_KEY'],
  ] as const)('%s %s %s', (harness, provider, login, secretKey) => {
    const body = accountBody({ ...accountDraft(), name: 'My Work!', harness, provider, login })
    expect([body.id, body.secretKey]).toEqual([`${harness}:my-work`, secretKey])
  })

  it('keeps its id when the name changes', () => {
    const def = { id: 'claude:btd', harness: 'claude', env: [] } as unknown as AgentAccountDef
    expect(accountBody({ ...accountDraft(def), name: 'Other' }, def).id).toBe('claude:btd')
  })
})

describe('the price of an account', () => {
  const draft = { ...pricingDraft({ account: 'claude:a', kind: 'none' } as never), fee: '200', card: 'z' }
  it.each([
    ['none', { kind: 'none' }],
    ['card', { kind: 'card', card: 'z' }],
    ['subscription', { kind: 'subscription', fee: 200, period: 'monthly', renewDay: 1 }],
  ] as const)('%s', (kind, sent) => {
    expect(pricingBody('claude:a', { ...draft, kind })).toEqual({ account: 'claude:a', ...sent })
  })

  it('refuses a fee that is not a number', () => {
    expect(() => pricingBody('claude:a', { ...draft, kind: 'subscription', fee: '' })).toThrow(
      'The fee is not a number.',
    )
  })
})

describe('a rate card', () => {
  const row = (model: string, validFrom: string, input = 1) => ({ model, validFrom, input }) as RateRow
  const card = {
    id: 'c',
    name: 'C',
    rows: [row('a', '2026-01-01'), row('b', '2026-01-01'), row('a', '2026-06-01', 2)],
  } as unknown as RateCard

  it('gives the rows in force on a day', () => {
    expect(rowsOn(card, '2026-12-25')).toEqual([row('a', '2026-06-01', 2), row('b', '2026-01-01')])
    expect(rowsOn(card, '2025-01-01')).toEqual([])
  })

  it('changes only the row of the form', () => {
    const [first, ...rest] = card.rows as [RateRow, ...RateRow[]]
    expect(withRow(card, row('a', '2026-01-01', 9), first).rows).toEqual([row('a', '2026-01-01', 9), ...rest])
    expect(withoutRow(card, first).rows).toEqual(rest)
  })

  it('starts new rates from a date one time', () => {
    const next = copyDay(card, rowsOn(card, '2026-12-25'), '2027-01-01')
    expect(rowsOn(next, '2027-01-01').map((r) => r.validFrom)).toEqual(['2027-01-01', '2027-01-01'])
    expect(() => copyDay(next, [], '2027-01-01')).toThrow('The card has rates from 2027-01-01.')
  })
})

it('sets the pacing of one account and leaves the others', () => {
  const settings = {
    revision: 1,
    reserve: { fiveHour: 10, week: 0, month: 0 },
    accounts: [{ account: 'x', off: true }],
  } as never
  for (const choice of ['off', '30', 'follow']) {
    const next = withPaceChoice(settings, 'y', choice)
    expect([paceChoice(next, 'y'), paceChoice(next, 'x')]).toEqual([choice, 'off'])
  }
})

import { describe, expect, it } from 'vitest'
import type { TokenUsageGroup, TokenUsagePage } from '../../api/wire/token-usage'
import type { EpicMember } from '../../api/wire/work'
import { usageFigures } from './usageModel'

const tokens = (input: number) => ({
  input,
  output: 0,
  cacheRead: 0,
  cacheWrite5m: 0,
  cacheWrite1h: 0,
  reasoning: 0,
})

// A group of `n` input tokens. With usd, the model of the group has a price.
function group(key: Record<string, string>, n: number, usd?: number, agents = 1): TokenUsageGroup {
  const cost = {
    usd: usd ?? 0,
    listUsd: usd ?? 0,
    provisional: false,
    unpricedTokens: usd === undefined ? n : 0,
    ...(usd === undefined ? { unpricedModels: ['glm'] } : {}),
  }
  return { key, tokens: tokens(n), cost, agents, messages: 1, models: [], first: '', last: '' }
}

function page(groups: TokenUsageGroup[]): TokenUsagePage {
  const n = groups.reduce((sum, g) => sum + g.tokens.input, 0)
  const unpriced = groups.reduce((sum, g) => sum + (g.cost?.unpricedTokens ?? 0), 0)
  const cost = {
    usd: groups.reduce((sum, g) => sum + (g.cost?.usd ?? 0), 0),
    listUsd: 0,
    provisional: false,
    unpricedTokens: unpriced,
    ...(unpriced ? { unpricedModels: ['glm'] } : {}),
  }
  const total = { tokens: tokens(n), cost, messages: groups.length }
  return { by: [], groups, total, more: false, since: '', until: '', tz: 'UTC' }
}

const member = (key: string, state: string) => ({ key, state, title: key }) as EpicMember
const members = [member('A-1', 'working'), member('A-2', 'done'), member('A-3', 'ready')]

function figures(usd: (number | undefined)[], agents: number) {
  const [a, b] = usd
  return usageFigures(
    {
      model: page([group({ model: 'claude-opus-5-6' }, 10, a), group({ model: 'glm' }, 30, b)]),
      dayPhase: page([
        group({ day: '2026-12-28', phase: 'work' }, 10, a),
        group({ day: '2026-12-25', phase: '' }, 30, b),
      ]),
      itemPhase: page([
        group({ item: 'A-1', phase: 'work' }, 10, a, agents),
        group({ item: '', phase: 'other' }, 30, b),
      ]),
      scope: page([group({ scope: 'main' }, 1, 0, 2), group({ scope: 'subagent' }, 1, 0, 5)]),
    },
    members,
    'EPIC-AB',
    'cost',
  )
}

describe('usageFigures', () => {
  it.each([
    ['no price', [undefined, undefined], 'tokens', false, ['EPIC-AB', 'A-1']],
    ['some with no price', [4, undefined], 'cost', true, ['A-1', 'EPIC-AB']],
  ] as const)('%s', (_, usd, show, priced, items) => {
    const f = figures([...usd], 1)
    expect([f.show, f.priced, f.unpriced]).toEqual([show, priced, ['glm']])
    expect(f.items.map((i) => i.key)).toEqual(items)
    expect(f.phases.map((p) => p.name)).toEqual(['Work', 'No phase'])
    expect(f.days.map((d) => d.label)).toEqual(['25 Dec', '28 Dec'])
    expect([f.period, f.tiles.agents, f.tiles.tokens]).toEqual(['25 to 28 Dec', 7, 40])
    expect(f.models.map((m) => [m.name, m.priced])).toEqual([
      ['Opus 5.6', usd[0] !== undefined],
      ['glm', false],
    ])
  })

  it.each([
    [1, 'The other 2 items show no tokens of their own.'],
    [3, 'The other 2 items show no tokens of their own. Subagents of A-1 did their work.'],
  ])('with %i agents on the largest item', (agents, sentence) => {
    expect(figures([4, 1], agents).others).toBe(sentence)
  })
})

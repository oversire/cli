// The pure part of the Usage tab: pages of /v1/usage become the tiles and the charts.
import { modelName, tokenTotal } from '../../api/usage'
import type { CostKinds, TokenUsageGroup, TokenUsagePage, TokenUsageTotal } from '../../api/wire/token-usage'
import type { EpicMember } from '../../api/wire/work'
import type { Series, Stack } from '../../ui/Charts'
import { day } from './model'

export type Show = 'cost' | 'tokens'

const PHASES: (Series & { id: string })[] = [
  { id: 'orchestration', name: 'Orchestration', color: 'var(--s1)', pattern: 0 },
  { id: 'work', name: 'Work', color: 'var(--s2)', pattern: 1 },
  { id: 'specCheck', name: 'Spec check', color: 'var(--s3)', pattern: 4 },
  { id: 'review', name: 'Review', color: 'var(--s4)', pattern: 2 },
  { id: 'plan', name: 'Plan', color: 'var(--s5)', pattern: 3 },
  { id: 'other', name: 'No phase', color: 'var(--s0)', pattern: 5 },
]

// The token kinds of a model, and the counts that each one adds.
export const KINDS: (Series & { of: (keyof CostKinds)[] })[] = [
  { name: 'Cache read', color: 'var(--s1)', pattern: 0, of: ['cacheRead'] },
  { name: 'Cache write', color: 'var(--s2)', pattern: 1, of: ['cacheWrite5m', 'cacheWrite1h'] },
  { name: 'Output', color: 'var(--s3)', pattern: 4, of: ['output'] },
  { name: 'Input', color: 'var(--s4)', pattern: 2, of: ['input'] },
]

// False when no token of the total has a price.
export const priced = (t: TokenUsageTotal): boolean =>
  !!t.cost && t.cost.unpricedTokens < tokenTotal(t.tokens)

export type ModelFigure = {
  id: string
  name: string
  priced: boolean
  value: number // of the chosen measure
  parts: number[] // of the chosen measure, in the order of KINDS
  tokens: number[] // in the order of KINDS
  usd: number[] // in the order of KINDS
  totalTokens: number
  totalUsd: number
}

export type ItemFigure = { key: string; value: number; parts: number[] } // parts in the order of `phases`

export type UsageFigures = {
  show: Show // tokens when no model has a price
  priced: boolean
  unpriced: string[] // the models with no price
  period: string // "25 to 28 Dec"
  tiles: { usd: number; tokens: number; cacheShare: number; agents: number; messages: number }
  phases: Series[]
  days: Stack[]
  models: ModelFigure[]
  items: ItemFigure[]
  others: string // the sentence about the items with no tokens
}

type Pages = Record<'model' | 'dayPhase' | 'itemPhase' | 'scope', TokenUsagePage>

const phaseOf = (g: TokenUsageGroup) => (PHASES.some((p) => p.id === g.key.phase) ? g.key.phase : 'other')

function periodText(days: string[]): string {
  const first = days[0]
  const last = days.at(-1)
  if (!first || !last) return ''
  if (first === last) return day(first)
  const sameMonth = first.slice(0, 7) === last.slice(0, 7)
  return `${sameMonth ? Number(first.slice(8)) : day(first)} to ${day(last)}`
}

function modelFigure(g: TokenUsageGroup, show: Show): ModelFigure {
  const id = g.key.model ?? ''
  const tokens = KINDS.map((k) => k.of.reduce((sum, f) => sum + g.tokens[f], 0))
  const usd = KINDS.map((k) => k.of.reduce((sum, f) => sum + (g.cost?.byKind?.[f] ?? 0), 0))
  const parts = show === 'cost' ? usd : tokens
  return {
    id,
    name: id ? modelName(id) : 'Unknown model',
    priced: priced(g),
    value: parts.reduce((a, b) => a + b, 0),
    parts,
    tokens,
    usd,
    totalTokens: tokenTotal(g.tokens),
    totalUsd: g.cost?.usd ?? 0,
  }
}

export function usageFigures(
  pages: Pages,
  members: EpicMember[],
  epicKey: string,
  wanted: Show,
): UsageFigures {
  const total = pages.model.total
  const hasPrice = priced(total)
  const show = hasPrice ? wanted : 'tokens'
  const value = (g: TokenUsageGroup) => (show === 'cost' ? (g.cost?.usd ?? 0) : tokenTotal(g.tokens))

  const shown = PHASES.filter((p) => pages.dayPhase.groups.some((g) => phaseOf(g) === p.id))
  // The values of the groups by a key and by phase.
  const byPhase = (groups: TokenUsageGroup[], key: (g: TokenUsageGroup) => string) => {
    const out = new Map<string, number[]>()
    for (const g of groups) {
      const parts = out.get(key(g)) ?? shown.map(() => 0)
      const at = shown.findIndex((p) => p.id === phaseOf(g))
      parts[at] = (parts[at] ?? 0) + value(g)
      out.set(key(g), parts)
    }
    return [...out]
  }
  // Work with no item is the work of the epic.
  const itemOf = (g: TokenUsageGroup) => g.key.item || epicKey

  const days = byPhase(pages.dayPhase.groups, (g) => g.key.day ?? '')
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([key, parts]) => ({ key, label: day(key), parts }))
  const items = byPhase(pages.itemPhase.groups, itemOf)
    .map(([key, parts]) => ({ key, parts, value: parts.reduce((a, b) => a + b, 0) }))
    .sort((a, b) => b.value - a.value || a.key.localeCompare(b.key))

  const silent = members.filter((m) => !items.some((i) => i.key === m.key))
  let others = ''
  if (silent.length) {
    others =
      silent.length === 1
        ? 'The other item shows no tokens of its own.'
        : `The other ${silent.length} items show no tokens of their own.`
    const top = items[0]?.key
    const many = pages.itemPhase.groups.some((g) => itemOf(g) === top && (g.agents ?? 0) > 1)
    if (many && silent.some((m) => m.state === 'done'))
      others += ` Subagents of ${top === epicKey ? 'the epic' : top} did their work.`
  }

  return {
    show,
    priced: hasPrice,
    unpriced: total.cost?.unpricedModels ?? [],
    period: periodText(days.map((d) => d.key)),
    tiles: {
      usd: total.cost?.usd ?? 0,
      tokens: tokenTotal(total.tokens),
      cacheShare: total.tokens.cacheRead / (tokenTotal(total.tokens) || 1),
      agents: pages.scope.groups.reduce((sum, g) => sum + (g.agents ?? 0), 0),
      messages: total.messages,
    },
    phases: shown,
    days,
    models: pages.model.groups.map((g) => modelFigure(g, show)).sort((a, b) => a.id.localeCompare(b.id)),
    items,
    others,
  }
}

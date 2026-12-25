// The pure logic of the pages Agents, Accounts, Prices and AI. The daemon validates each record.
// These functions only shape what the forms send.
import type { AgentSecretKey } from '../../../api/wire/daemon'
import type { PaceSettings } from '../../../api/wire/pace'
import type {
  AccountPricing,
  AgentAccountDef,
  AgentAccountLogin,
  AgentDef,
  AgentEnvVar,
  AgentMode,
  AgentProvider,
  RateCard,
  RateRow,
} from '../../../api/wire/store'

export type Opt = { value: string; label: string }

// The select keeps a saved value that the list does not have.
export function options(values: (string | Opt)[], current?: string): Opt[] {
  const list = values.map((v) => (typeof v === 'string' ? { value: v, label: v } : v))
  if (current === undefined || list.some((o) => o.value === current)) return list
  return [...list, { value: current, label: current || 'Not set' }]
}

// The part of an id after the colon, and the id of a rate card: a-z, 0-9 and -, at most 48.
export function slug(name: string): string {
  return name
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+/, '')
    .slice(0, 48)
    .replace(/-+$/, '')
}

const NO_EFFORT = ['opencode', 'opencode2', 'gemini', 'cursor']
const EFFORTS = ['low', 'medium', 'high', 'xhigh', 'max']
const MODES: Partial<Record<string, AgentMode[]>> = {
  claude: ['ask', 'plan', 'acceptEdits', 'skip'],
  codex: ['ask', 'skip'],
}
export const MODE_WORDS: Record<AgentMode, string> = {
  ask: 'Ask',
  plan: 'Plan',
  acceptEdits: 'Accept edits',
  skip: 'Skip permissions',
}

export function effortOptions(harness: string, current: string): Opt[] {
  const list = harness && !NO_EFFORT.includes(harness) ? EFFORTS : []
  return options([{ value: '', label: 'Auto' }, ...list], current)
}

export function modeOptions(harness: string, current: string): Opt[] {
  const list = (MODES[harness] ?? []).map((m) => ({ value: m, label: MODE_WORDS[m] }))
  return options([{ value: '', label: 'Default' }, ...list], current)
}

export function providerOptions(harness: string, current: string): Opt[] {
  const list =
    harness === 'codex'
      ? ['openai', 'custom']
      : ['anthropic', 'bedrock', 'vertex', 'openrouter', 'zai', 'custom']
  return options(list, current)
}

export const LOGIN_WORDS: Record<AgentAccountLogin, string> = {
  subscription: 'Subscription login of the machine',
  oauth: 'OAuth token',
  api_key: 'API key',
}

export const MODEL_ALIASES = ['default', 'opus', 'sonnet', 'haiku', 'small']

// The env key of the secret when the form names none.
export function secretKeyFor(harness: string, login: AgentAccountLogin, provider: AgentProvider): string {
  if (login === 'subscription') return ''
  if (harness === 'codex') return 'OPENAI_API_KEY'
  if (harness !== 'claude') return ''
  if (login === 'oauth') return 'CLAUDE_CODE_OAUTH_TOKEN'
  return provider === 'anthropic' ? 'ANTHROPIC_API_KEY' : 'ANTHROPIC_AUTH_TOKEN'
}

// An env row of a form. The value of a secret is never here.
export type EnvDraft = { key: string; value: string; secret: boolean }

export const envDrafts = (env: AgentEnvVar[]): EnvDraft[] =>
  env.map((v) => ({ key: v.key, value: v.value ?? '', secret: v.secret }))

export const envOf = (rows: EnvDraft[]): AgentEnvVar[] =>
  rows
    .filter((r) => r.key.trim())
    .map((r) =>
      r.secret ? { key: r.key.trim(), secret: true } : { key: r.key.trim(), value: r.value, secret: false },
    )

// The secrets that a save leaves with no row: the home deletes them.
export function droppedSecrets(
  before: string[],
  after: string[],
  stored: AgentSecretKey[],
): AgentSecretKey[] {
  return stored.filter((s) => before.includes(s.key) && !after.includes(s.key))
}

// The keys of a record that hold a secret.
export function secretKeys(record?: { env: AgentEnvVar[]; secretKey?: string }): string[] {
  if (!record) return []
  const rows = record.env.filter((v) => v.secret).map((v) => v.key)
  return record.secretKey ? [record.secretKey, ...rows] : rows
}

export type AgentDraft = {
  name: string
  cli: string
  account: string
  model: string
  effort: string
  mode: string
  flags: string // one on each line
  command: string
  runsOn: string[]
  env: EnvDraft[]
}

export function agentDraft(def?: AgentDef): AgentDraft {
  return {
    name: def?.name ?? '',
    cli: def ? (def.cli ?? '') : 'claude',
    account: def?.account ?? '',
    model: def?.model ?? '',
    effort: def?.effort ?? '',
    mode: def?.mode ?? '',
    flags: (def?.flags ?? []).join('\n'),
    command: def?.command ?? '',
    runsOn: def?.runsOn ?? [],
    env: envDrafts(def?.env ?? []),
  }
}

// An empty field is absent. updatedAt of the opened record lets the daemon refuse a stale save.
export function agentBody(d: AgentDraft, opened?: AgentDef) {
  const flags = d.flags
    .split('\n')
    .map((f) => f.trim())
    .filter(Boolean)
  return {
    name: d.name.trim(),
    ...present({ cli: d.cli, account: d.account, model: d.model.trim(), effort: d.effort, mode: d.mode }),
    ...present({ command: d.command.trim(), flags, runsOn: d.runsOn }),
    env: envOf(d.env),
    ...present({ updatedAt: opened?.updatedAt }),
  }
}

// Drops the empty texts, lists and objects.
function present<T extends Record<string, unknown>>(fields: T): Partial<T> {
  return Object.fromEntries(
    Object.entries(fields).filter(
      ([, v]) => v !== undefined && v !== '' && !(typeof v === 'object' && !Object.keys(v ?? {}).length),
    ),
  ) as Partial<T>
}

export type AccountDraft = {
  name: string
  harness: string
  provider: AgentProvider
  baseUrl: string
  region: string
  login: AgentAccountLogin
  secretKey: string
  models: Record<string, string>
  env: EnvDraft[]
  machines: string[]
}

export function accountDraft(def?: AgentAccountDef): AccountDraft {
  return {
    name: def?.label ?? def?.id.split(':')[1] ?? '',
    harness: def?.harness ?? 'claude',
    provider: def?.provider ?? 'anthropic',
    baseUrl: def?.baseUrl ?? '',
    region: def?.region ?? '',
    login: def?.login ?? 'subscription',
    secretKey: def?.secretKey ?? '',
    models: { ...def?.models },
    env: envDrafts(def?.env ?? []),
    machines: def?.machines ?? [],
  }
}

export function accountID(d: AccountDraft, opened?: AgentAccountDef): string {
  if (opened) return opened.id
  const name = slug(d.name)
  return name ? `${d.harness}:${name}` : ''
}

export function accountBody(d: AccountDraft, opened?: AgentAccountDef) {
  const login = d.login
  const secretKey =
    login === 'subscription' ? '' : d.secretKey.trim() || secretKeyFor(d.harness, login, d.provider)
  const cloud = d.provider === 'bedrock' || d.provider === 'vertex'
  const models = Object.fromEntries(Object.entries(d.models).filter(([, id]) => id.trim()))
  return {
    id: accountID(d, opened),
    harness: d.harness,
    provider: d.provider,
    login,
    ...present({ label: d.name.trim(), secretKey, baseUrl: d.baseUrl.trim() }),
    ...present({ region: cloud ? d.region.trim() : '', models, machines: d.machines }),
    env: envOf(d.env),
    ...present({ importedFrom: opened?.importedFrom, updatedAt: opened?.updatedAt }),
  }
}

// A number of a form field. An empty field is an error, not 0.
export function num(label: string, text: string): number {
  const n = Number(text.trim())
  if (!text.trim() || !Number.isFinite(n)) throw new Error(`${label} is not a number.`)
  return n
}

export type PricingDraft = {
  kind: AccountPricing['kind']
  fee: string
  period: 'monthly' | 'yearly'
  renewDay: string
  renewMonth: string
  weighCard: string
  card: string
  discount: string
}

export function pricingDraft(p: AccountPricing): PricingDraft {
  return {
    kind: p.kind,
    fee: String(p.fee ?? ''),
    period: p.period ?? 'monthly',
    renewDay: String(p.renewDay ?? 1),
    renewMonth: String(p.renewMonth ?? 1),
    weighCard: p.weighCard ?? '',
    card: p.card ?? '',
    discount: String(p.discountPct ?? ''),
  }
}

export function pricingBody(account: string, d: PricingDraft) {
  if (d.kind === 'none') return { account, kind: d.kind }
  if (d.kind === 'card') {
    const discountPct = d.discount.trim() ? num('The discount', d.discount) : undefined
    return { account, kind: d.kind, ...present({ card: d.card, discountPct }) }
  }
  const yearly = d.period === 'yearly'
  return {
    account,
    kind: d.kind,
    fee: num('The fee', d.fee),
    period: d.period,
    renewDay: num('The renew day', d.renewDay),
    ...present({ renewMonth: yearly ? num('The renew month', d.renewMonth) : undefined }),
    ...present({ weighCard: d.weighCard }),
  }
}

export const RATES = [
  ['input', 'Input'],
  ['output', 'Output'],
  ['write5m', 'Cache write, 5 minutes'],
  ['write1h', 'Cache write, 1 hour'],
  ['cacheRead', 'Cache read'],
] as const

export type RowDraft = Record<(typeof RATES)[number][0] | 'model' | 'validFrom' | 'note', string>

export function rowDraft(row: Partial<RateRow>): RowDraft {
  return {
    model: row.model ?? '',
    validFrom: row.validFrom ?? '',
    note: row.note ?? '',
    input: String(row.input ?? ''),
    output: String(row.output ?? ''),
    write5m: String(row.write5m ?? ''),
    write1h: String(row.write1h ?? ''),
    cacheRead: String(row.cacheRead ?? ''),
  }
}

export function rowOf(d: RowDraft): RateRow {
  const rate = (key: (typeof RATES)[number][0], label: string) => num(label, d[key])
  return {
    model: d.model.trim(),
    validFrom: d.validFrom,
    input: rate('input', 'Input'),
    output: rate('output', 'Output'),
    write5m: rate('write5m', 'Cache write, 5 minutes'),
    write1h: rate('write1h', 'Cache write, 1 hour'),
    cacheRead: rate('cacheRead', 'Cache read'),
    ...present({ note: d.note.trim() }),
  }
}

const sameRow = (a: RateRow, b: RateRow) => a.model === b.model && a.validFrom === b.validFrom

// The card with the new row in the place of the old one, or at the end.
export function withRow(card: RateCard, row: RateRow, old?: RateRow): RateCard {
  if (!old) return { ...card, rows: [...card.rows, row] }
  return { ...card, rows: card.rows.map((r) => (sameRow(r, old) ? row : r)) }
}

export const withoutRow = (card: RateCard, old: RateRow): RateCard => ({
  ...card,
  rows: card.rows.filter((r) => !sameRow(r, old)),
})

// New rates from a date: the rows that are in force on `from` start again on `to`.
export function copyDay(card: RateCard, rows: RateRow[], to: string): RateCard {
  if (!to) throw new Error('Choose the first day of the new rates.')
  if (card.rows.some((r) => r.validFrom === to)) throw new Error(`The card has rates from ${to}.`)
  return { ...card, rows: [...card.rows, ...rows.map((r) => ({ ...r, validFrom: to }))] }
}

// The rows that are in force on a day: the latest row of each model that starts on or before it.
export function rowsOn(card: RateCard, day: string): RateRow[] {
  const models = new Map<string, RateRow>()
  for (const r of [...card.rows].sort((a, b) => a.validFrom.localeCompare(b.validFrom))) {
    if (r.validFrom <= day) models.set(r.model, r)
  }
  return [...models.values()].sort((a, b) => a.model.localeCompare(b.model))
}

export const usd = (n: number): string =>
  n.toLocaleString('en-US', { style: 'currency', currency: 'USD', maximumFractionDigits: 6 })

export const dateTime = (iso: string): string =>
  new Date(iso).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })

export const plural = (n: number, word: string): string => `${n} ${word}${n === 1 ? '' : 's'}`

// The pacing of one account: "follow" the settings, "off", or a reserve of its own for 5 hours.
export function paceChoice(s: PaceSettings, account: string): string {
  const own = s.accounts?.find((a) => a.account === account)
  if (own?.off) return 'off'
  return own?.reserve ? String(own.reserve.fiveHour) : 'follow'
}

export function withPaceChoice(s: PaceSettings, account: string, choice: string): PaceSettings {
  const rest = (s.accounts ?? []).filter((a) => a.account !== account)
  if (choice === 'follow') return { ...s, accounts: rest }
  const own =
    choice === 'off' ? { off: true } : { reserve: { ...s.reserve, fiveHour: num('The reserve', choice) } }
  return { ...s, accounts: [...rest, { account, ...own }] }
}

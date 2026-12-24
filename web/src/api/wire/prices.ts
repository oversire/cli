// Generated from contract/schema/prices.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as store from './store'
import type * as tokenUsage from './token-usage'

export type AccountPeriod = {
  ended: boolean
  since: Date
  until: Date
}

export type AccountPriceView = {
  account: store.AgentAccountDefID
  cost: tokenUsage.UsageCost
  example?: CostExample
  factor?: number
  label?: string
  macLogin?: boolean
  period: AccountPeriod
  pricing: store.AccountPricing
  referenceCard?: store.RateCardID
  referenceUsd?: number
  tokens: number
  weighedUsd?: number
}

export type AgentPriceView = {
  account?: store.AgentAccountDefID
  agent: string
  card?: store.RateCardID
  discountPct?: number
  factor?: number
  fee?: number
  kind: "subscription" | "card" | "none"
  model?: string
  period?: "monthly" | "yearly"
  row?: store.RateRow
}

export type CostExample = {
  item: string
  listUsd: number
  usd: number
}

export type Date = string

export type Day = string

export type PricesPage = {
  accounts: AccountPriceView[]
  agents: AgentPriceView[]
  at: Date
  cards: RateCardView[]
  tz: string
  unpriced: UnpricedModel[]
}

export type RateCardView = {
  builtIn: boolean
  card: store.RateCard
  dates: Day[]
  edited: boolean
  inForce?: store.RateRow[]
  usedBy: store.AgentAccountDefID[]
  weighFor: store.AgentAccountDefID[]
}

export type UnpricedModel = {
  accounts: string[]
  model: string
  tokens: number
}

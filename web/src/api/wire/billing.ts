// Generated from contract/schema/billing.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type AutoTopUp = {
  amountMicroUSD: MicroUSD
  thresholdMicroUSD: MicroUSD
}

export type BillingState = {
  autoTopUp?: AutoTopUp
  balanceMicroUSD: MicroUSD
  dailyCapMicroUSD: MicroUSD
  grantMicroUSD: MicroUSD
  grantUsedMicroUSD: MicroUSD
  notice80Sent: boolean
  periodEnd: Date
  periodStart: Date
  plan: string
}

export type Date = string

export type LedgerEntry = {
  amountMicroUSD: MicroUSD
  at: Date
  id: string
  kind: LedgerKind
  note?: string
  ref?: string
}

export type LedgerKind = "grant" | "topup" | "usage" | "refund" | "adjust"

export type MicroUSD = number

export type UsageRow = {
  at: Date
  cachedTokens: number
  costMicroUSD: MicroUSD
  endpoint: string
  id: string
  inputTokens: number
  jobRun: string
  model: string
  outputTokens: number
  taskKind: string
}

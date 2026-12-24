// Generated from contract/schema/account.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as refs from './refs'

export type CloudHandover = {
  device: string
  hub: string
  on: boolean
  token: string
}

export type CloudHandoverAnswer = {
  signedOut: boolean
  taken: boolean
}

export type CloudLoginResult = {
  device: string
  role?: DeviceRole
  url: string
}

export type Date = string

export type DeviceRole = "client" | "runner" | "reporter"

export type HookRoute = string

export type OverSireAccount = {
  createdAt: Date
  email: string
  hookRoute: HookRoute
  id: string
  plan: string
  stripeCustomer?: string
}

export type PairResult = {
  account: string
  deviceId: string
  hookRoute: HookRoute
  role: DeviceRole
  token: string
}

export type WhoAmI = {
  account?: string | null
  deviceId: string
  hookRoute?: HookRoute | null
  role?: DeviceRole
}

export type AccountConfig = {
  account: refs.AccountID
  secretKeys: string[]
  values: Record<string, string>
}

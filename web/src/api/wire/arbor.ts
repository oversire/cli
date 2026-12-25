// Generated from contract/schema/arbor.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type ArborInfo = {
  loopback?: string
  state: ArborStateName
  tailnet?: string
  version?: string
}

export type ArborSettings = {
  enabled: boolean
  via?: string
}

export type ArborState = {
  checkedAt?: Date
  enabled: boolean
  error?: string
  folders: string[]
  home?: string
  loopback?: string
  minVersion: string
  owner?: string
  pid?: number
  state: ArborStateName
  tailnet?: string
  version?: string
  workspaces: string[]
}

export type ArborStateName = "off" | "starting" | "running" | "old" | "failed" | "unsupported"

export type Date = string

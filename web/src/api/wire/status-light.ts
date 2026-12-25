// Generated from contract/schema/status-light.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type StatusLight = {
  badge: "none" | "hourglass" | "cross" | "check"
  dot: boolean
  label: string
  limit: "" | "high" | "reached"
  problem: boolean
  pulse: boolean
  shots: number
  state: "none" | "running" | "failed" | "passing"
  verifyWait: boolean
}

export type StatusLightFrame = {
  light: StatusLight
  type: "statusLight"
}

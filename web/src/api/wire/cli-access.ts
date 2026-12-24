// Generated from contract/schema/cli-access.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type Access = {
  cli: "allowed" | "humanOnly" | "excluded"
  id: string
  kind: "read" | "change" | "outward" | "settings"
  reason?: string
  thisMac?: boolean
}

export type CliAccess = {
  actions: Access[]
}

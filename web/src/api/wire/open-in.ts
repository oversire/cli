// Generated from contract/schema/open-in.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type OpenInRequest = {
  artifact?: string
  file?: string
  in: "finder" | "terminal"
  key?: string
  logs?: boolean
  session?: string
}

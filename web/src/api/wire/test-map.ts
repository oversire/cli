// Generated from contract/schema/test-map.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as verifyRun from './verify-run'

export type Date = string

export type TestDirCount = {
  dir: string
  files: number
}

export type TestGraph = {
  base?: string
  branch?: string
  builtAt: Date
  imports?: Record<string, string[]>
  kind: TestMapKind
  machine?: string
  manifest: string
  repo: string
  suite: string
  units: TestGraphUnit[]
  version: number
}

export type TestGraphUnit = {
  args?: string[]
  deps?: string[]
  label?: string
  name: string
  reads: TestRead[]
}

export type TestMap = {
  pending?: TestMapProposal
  repo: string
  revision: number
  state: TestMapState
  suites: TestMapSuite[]
  updatedAt: Date
  updatedBy?: string
}

export type TestMapAction = "created" | "edited" | "refreshed" | "proposed" | "approved" | "rejected" | "restored"

export type TestMapDecide = {
  approve: boolean
  base: number
  project?: string
  suites?: TestMapSuite[]
}

export type TestMapExplain = {
  argv: string[]
  dir: string
}

export type TestMapExport = {
  maps: TestMap[]
  revisions: TestMapRevision[]
  settings: verifyRun.VerifyRepoSettings[]
}

export type TestMapFrame = {
  repo: string
  revision: number
  type: "testMap"
}

export type TestMapHistory = {
  revisions: TestMapRevision[]
}

export type TestMapKind = "swiftpm" | "go" | "xcode" | "node" | "cargo" | "ai" | "manual"

export type TestMapOutline = {
  ciCommands?: string[]
  dirs: TestDirCount[]
  head?: string
  manifests: string[]
  paths: string[]
  repo: string
  truncated?: boolean
}

export type TestMapProposal = {
  at: Date
  base: number
  engine?: string
  mode: "draft" | "check"
  notes?: string[]
  suites: TestMapSuite[]
}

export type TestMapPut = {
  base: number
  project?: string
  state: TestMapState
  suites: TestMapSuite[]
}

export type TestMapRestore = {
  base: number
  project?: string
  revision: number
}

export type TestMapRevision = {
  action: TestMapAction
  actor: string
  actorType: "human" | "agent" | "system"
  at: Date
  map: TestMap
  repo: string
  revision: number
  summary?: string
  via?: string
}

export type TestMapRule = {
  glob: string
  note?: string
  source?: TestMapSource
  target: TestMapTarget
  units?: string[]
}

export type TestMapSource = "default" | "user" | "ai"

export type TestMapState = "active" | "off"

export type TestMapSuite = {
  command?: string[]
  id: string
  kind: TestMapKind
  options?: Record<string, string>
  root: string
  rules?: TestMapRule[]
  units?: TestMapUnit[]
}

export type TestMapTarget = "all" | "none" | "units"

export type TestMapUnit = {
  args?: string[]
  globs: string[]
  name: string
}

export type TestMapView = {
  graphs?: TestGraph[]
  pending?: TestMapProposal
  repo: string
  revision: number
  state: TestMapState
  suites: TestMapSuite[]
  suspects?: TestSuspect[]
  unmapped?: TestUnmapped
  updatedAt: Date
  updatedBy?: string
}

export type TestMapsPage = {
  maps: TestMapView[]
}

export type TestRead = {
  deep?: boolean
  path: string
}

export type TestSuspect = {
  at: Date
  run: string
  suite: string
  unit: string
}

export type TestUnmapped = {
  base?: string
  dirs: TestDirCount[]
  files: number
}

export type UnitPass = {
  at: Date
  key: string
  machine: string
  repo: string
  run: string
  suite: string
  unit: string
}

export type UnitPassQuery = {
  keys: string[]
}

export type UnitPassesPage = {
  passes: UnitPass[]
}

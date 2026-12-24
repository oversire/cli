// Generated from contract/schema/link.json by "go test ./web -run TestWireTypes -update". Do not edit.
import type * as daemon from './daemon'

export type AppPresence = {
  idle: number
}

export type Focus = string

export type OpenRequest = {
  agent?: string
  focus?: Focus
  on?: daemon.MachineName
  path: RoutePath
}

export type OpenResult = {
  group?: string
  how: "click" | "input" | "on"
  id: string
  idle?: number
  machine: daemon.MachineName
}

export type OpenRoute = {
  agent?: string
  daemon: daemon.MachineName
  focus?: Focus
  id: string
  path: RoutePath
  source: "web" | "cli"
}

export type OpenRouteFrame = {
  open: OpenRoute
  type: "openRoute"
}

export type RouteHead = "home" | "inbox" | "intake" | "activity" | "work" | "mine" | "sessions" | "agents" | "queue" | "plan" | "runs" | "run" | "prs" | "insights" | "settings" | "project" | "item" | "epic" | "artifacts" | "pr" | "session" | "needs" | "groom" | "snap"

export type RoutePath = string

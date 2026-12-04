package main

// Gaps of F-EV (OVERSIRE-652). The family sub-item deletes this file and adds its commands to events_test.go.
func init() {
	gap("F-EV", "GET /v1/items/{key}/events", "events ls --item KEY [--tree]")
	gap("F-EV", "GET /v1/events/rows", "events ls [--kinds a,b] [--after N] [--limit N] [--json]")
}

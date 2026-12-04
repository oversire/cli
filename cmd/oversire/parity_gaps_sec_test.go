package main

// Gaps of F-SEC (OVERSIRE-652). The family sub-item deletes this file and adds its commands to secrets_test.go.
func init() {
	gap("F-SEC", "GET /v1/agent-secrets", "secrets ls [--agent A] [--json]")
	gap("F-SEC", "PUT /v1/agent-secrets/{scope}/{agent}/{key}", "secrets set KEY --agent A [--scope shared|local] (value on stdin)")
	gap("F-SEC", "DELETE /v1/agent-secrets/{scope}/{agent}/{key}", "secrets rm KEY --agent A [--scope S]")
}

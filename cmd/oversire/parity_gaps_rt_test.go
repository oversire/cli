package main

// Gaps of F-RT (OVERSIRE-652). The family sub-item deletes this file and adds its commands to runtime_test.go.
func init() {
	gap("F-RT", "GET /v1/agents/{agent}/models", "runtime models <agent>")
	gap("F-RT", "GET /v1/worktree-bindings", "worktree bindings [--key K|--dir D] [--json]")
	gap("F-RT", "GET /v1/worktrees", "worktree ls [--json]")
	gap("F-RT", "GET /v1/runtimes", "runtime ls [--json]")
	gap("F-RT", "POST /v1/runtimes/{id}/retry", "runtime retry <id>")
	gap("F-RT", "GET /v1/repos", "runtime repos [--json]")
	gap("F-RT", "GET /v1/workspaces", "workspace ls")
	gap("F-RT", "DELETE /v1/workspaces/{id}", "workspace rm ID")
	gap("F-RT", "worktree.remove", "worktree rm KEY [--force] [--line ID]... (humanOnly)")
}

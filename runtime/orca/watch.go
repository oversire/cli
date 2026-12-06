package orca

import (
	"context"

	vorca "github.com/trebi-ai/agent-visor/backend/orca"
)

// The Orca state types come from the orca backend of agent-visor. The app parses the same JSON in
// OrcaRuntime.cards(from:).
type (
	WorktreeCard = vorca.Worktree
	AgentCard    = vorca.Agent
	Terminal     = vorca.Terminal
)

// Worktrees gives the workspaces of the local Orca: the shared read of the visor backend, else
// `orca worktree ps`.
func (o *Orca) Worktrees(ctx context.Context) ([]WorktreeCard, error) {
	if s, ok := o.gate.Last(); ok {
		return s.Worktrees, nil
	}
	return o.cli.Worktrees(ctx)
}

// Terminals gives the terminals of the local Orca: the shared read of the visor backend, else
// `orca terminal list`.
func (o *Orca) Terminals(ctx context.Context) ([]Terminal, error) {
	if s, ok := o.gate.Last(); ok {
		return s.Terminals, nil
	}
	return o.cli.Terminals(ctx)
}

// Reachable tells whether `orca status` reaches the local Orca runtime.
func (o *Orca) Reachable(ctx context.Context) bool { return o.cli.Reachable(ctx) }

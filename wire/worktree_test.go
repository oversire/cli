package wire

import "testing"

func TestWorktreeBindingRoundTrip(t *testing.T) {
	roundTrip[WorktreeBinding](t, "worktree-binding")
	roundTrip[WorktreeBindingsPage](t, "worktree-bindings-page")
	roundTrip[WorktreesPage](t, "worktrees-page")
}
